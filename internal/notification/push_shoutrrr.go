package notification

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	shoutrrr "github.com/nicholas-fedor/shoutrrr"
	router "github.com/nicholas-fedor/shoutrrr/pkg/router"
	"github.com/nicholas-fedor/shoutrrr/pkg/services/specialized/generic"
	stypes "github.com/nicholas-fedor/shoutrrr/pkg/types"
	"github.com/nicholas-fedor/shoutrrr/pkg/util/jsonclient"
	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/privacy"
)

// shoutrrrDefaultTimeout is applied when no per-provider timeout is configured,
// preventing indefinite hangs on unresponsive servers.
const shoutrrrDefaultTimeout = 30 * time.Second

const (
	// shoutrrrRedirectRefused starts the cause of a request that shoutrrr
	// stopped at a redirect. Its ErrRedirectRefused is in an internal package.
	shoutrrrRedirectRefused = "redirect not followed"
	// genericRedirectStatus follows generic.ErrUnexpectedStatus for a 3xx reply.
	genericRedirectStatus = ": 3"
	// shoutrrrURLNumber precedes the number of the rejected URL in an error.
	shoutrrrURLNumber = ": URL "
)

// ShoutrrrProvider sends via nicholas-fedor/shoutrrr
// Creates a single sender for multiple URLs.
type ShoutrrrProvider struct {
	name    string
	enabled bool
	urls    []string
	types   map[string]bool
	sender  *router.ServiceRouter
	timeout time.Duration
}

func NewShoutrrrProvider(name string, enabled bool, urls, supportedTypes []string, timeout time.Duration) *ShoutrrrProvider {
	sp := &ShoutrrrProvider{
		name:    strings.TrimSpace(name),
		enabled: enabled,
		urls:    slices.Clone(urls),
		types:   map[string]bool{},
		timeout: timeout,
	}
	if sp.name == "" {
		sp.name = "shoutrrr"
	}
	if len(supportedTypes) == 0 {
		sp.types["error"] = true
		sp.types["warning"] = true
		sp.types["info"] = true
		sp.types["detection"] = true
		sp.types["system"] = true
	} else {
		for _, t := range supportedTypes {
			sp.types[t] = true
		}
	}
	return sp
}

func (s *ShoutrrrProvider) GetName() string          { return s.name }
func (s *ShoutrrrProvider) IsEnabled() bool          { return s.enabled }
func (s *ShoutrrrProvider) SupportsType(t Type) bool { return s.types[string(t)] }

func (s *ShoutrrrProvider) ValidateConfig() error {
	if !s.enabled {
		return nil
	}
	if len(s.urls) == 0 {
		return errors.Newf("at least one URL is required").Component("notification").Category(errors.CategoryConfiguration).Build()
	}
	// Build sender to validate URLs
	sender, err := shoutrrr.CreateSenderWithOptions(stypes.SenderOptions{}, s.urls...)
	if err != nil {
		return rejectedURLError(err, s.urls)
	}
	s.sender = sender
	// Apply configured timeout; fall back to a sane default to prevent indefinite hangs
	if s.timeout > 0 {
		s.sender.Timeout = s.timeout
	} else {
		s.sender.Timeout = shoutrrrDefaultTimeout
	}
	s.sender.SetLogger(log.New(io.Discard, "", 0))
	return nil
}

// rejectedURLError returns why shoutrrr rejected the service URLs, without credentials.
func rejectedURLError(err error, urls []string) error {
	// The text up to the URL number is shoutrrr's own and repeats nothing.
	message := err.Error()
	if _, detail, found := strings.Cut(message, shoutrrrURLNumber); found {
		message = detail
	}
	if slices.ContainsFunc(urls, func(u string) bool { return repeatsPasswordPart(message, u) }) {
		return errors.NewStd("a service URL was rejected, check its options, " +
			"and percent-encode special characters in the user name and password")
	}
	return privacy.WrapError(err)
}

// repeatsPasswordPart reports whether message repeats text of serviceURL that may
// belong to a password. An unescaped "/", "?" or "#" in a password ends the host
// part of the URL, so the rest of the password, up to the "@", is read as a path or
// options. Errors quote those in a form that privacy.ScrubMessage does not recognize.
func repeatsPasswordPart(message, serviceURL string) bool {
	_, rest, _ := strings.Cut(serviceURL, "://")
	start, end := strings.IndexAny(rest, "/?#"), strings.LastIndex(rest, "@")
	if start < 0 || end < start {
		return false
	}
	part := rest[start:end]
	if decoded, err := url.QueryUnescape(part); err == nil {
		part += " " + decoded
	}
	words := strings.FieldsFunc(part, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	message = strings.ToLower(message)
	return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(message, strings.ToLower(w)) })
}

func (s *ShoutrrrProvider) Send(ctx context.Context, n *Notification) error {
	if s.sender == nil {
		return errors.Newf("shoutrrr sender not initialized").Component("notification").Category(errors.CategoryIntegration).Build()
	}
	_ = ctx // router handles its own timeouts

	body := n.Message
	params := stypes.Params{}
	if n.Title != "" {
		params.SetTitle(n.Title)
	}
	// WrapError sanitizes any URLs that may contain tokens/credentials
	var firstErr error
	for _, e := range s.sender.Send(body, &params) {
		if isUnfollowedRedirect(e) {
			// Takes precedence over other errors: a retry would resend to this URL too.
			return privacy.WrapError(e)
		}
		if firstErr == nil {
			firstErr = e
		}
	}
	return privacy.WrapError(firstErr) // nil stays nil
}

// isUnfollowedRedirect reports whether err holds a redirect that shoutrrr
// refused to follow, or a 3xx reply without a Location header from a generic
// webhook or a service that reports a jsonclient.Error, such as ntfy and Gotify.
// It does not recognize a redirect loop, or a 3xx reply of other services. The
// server may have acted on the message before it redirected (a Google Apps Script
// web app does), so a retry can deliver the message twice.
func isUnfollowedRedirect(err error) bool {
	// A service that sends to several targets joins their errors.
	if joined, ok := errors.AsType[interface {
		error
		Unwrap() []error
	}](err); ok && slices.ContainsFunc(joined.Unwrap(), isUnfollowedRedirect) {
		return true
	}
	// A redirect refused by shoutrrr's redirect policy, on any service.
	if urlErr, ok := errors.AsType[*url.Error](err); ok && urlErr.Err != nil {
		return strings.HasPrefix(urlErr.Err.Error(), shoutrrrRedirectRefused)
	}
	// A 3xx reply without a Location header, on services that use the JSON client.
	if reply, ok := errors.AsType[jsonclient.Error](err); ok {
		return reply.StatusCode >= http.StatusMultipleChoices && reply.StatusCode < http.StatusBadRequest
	}
	// The same reply to a generic webhook, whose error has no status field.
	return errors.Is(err, generic.ErrUnexpectedStatus) &&
		strings.Contains(err.Error(), generic.ErrUnexpectedStatus.Error()+genericRedirectStatus)
}
