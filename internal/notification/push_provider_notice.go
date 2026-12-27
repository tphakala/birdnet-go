package notification

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/logger"
)

const (
	// rejectedNoticeSignature is the latch signature of every rejected provider
	// notice. Each rejectedProvider value has its own latch, so one value is enough.
	rejectedNoticeSignature = "rejected"

	// noticeKeySeparator joins the parts of a provider notice key. A NUL byte is
	// not valid in a URL.
	noticeKeySeparator = "\x00"
)

// rejectedProvider is an enabled push provider whose settings were rejected.
type rejectedProvider struct {
	name      string
	reason    string // scrubbed of credentials
	noticeKey string // tells two mistakes with the same reason apart; holds credentials, never shown
}

// rejectedProviderNotices keeps one bell notice per distinct rejected provider.
// It outlives the push dispatcher, so a reload leaves the notices of unchanged
// providers alone. It is guarded by dispatcherMu.
type rejectedProviderNotices struct {
	current []rejectedProvider
	latches map[rejectedProvider]*PersistentNotice
}

var (
	rejectedNotices rejectedProviderNotices

	// redirectNoticed holds the notice key of every provider whose refused
	// redirect was already reported in this process.
	redirectNoticed sync.Map
)

// sync raises a notice for each rejected provider and clears the notices of
// providers no longer in the list. Without a notification service it only
// records the list. The caller holds dispatcherMu.
func (n *rejectedProviderNotices) sync(rejected []rejectedProvider) {
	n.current = rejected
	svc := DefaultNoticeService()
	if svc == nil {
		return
	}
	if n.latches == nil {
		n.latches = make(map[rejectedProvider]*PersistentNotice)
	}
	for _, r := range rejected {
		if n.latches[r] == nil {
			latch := &PersistentNotice{}
			latch.SetRetry(func() { retryRejectedNotice(r) })
			n.latches[r] = latch
		}
	}
	for r := range n.latches {
		n.reconcile(svc, r)
	}
}

// reconcile raises the notice of r while r is in the current list, and clears it
// otherwise. A failed update is retried by the latch. The caller holds
// dispatcherMu.
func (n *rejectedProviderNotices) reconcile(svc NoticeService, r rejectedProvider) {
	latch := n.latches[r]
	due := slices.Contains(n.current, r)
	sig := ""
	if due {
		sig = rejectedNoticeSignature
	}
	err := latch.Reconcile(svc, func() (string, func() *Notification) {
		return sig, func() *Notification { return newRejectedProviderNotification(r) }
	})
	if err != nil {
		GetLogger().Warn("failed to update rejected push provider notification",
			logger.String("provider", r.name),
			logger.Error(err))
		return
	}
	if !due {
		latch.Stop()
		delete(n.latches, r)
	}
}

// retryRejectedNotice repeats the failed update of one notice. It leaves the
// other notices alone, because every failed update uses up one of the retries of
// its latch. It runs on a PersistentNotice timer goroutine, which holds no lock.
func retryRejectedNotice(r rejectedProvider) {
	dispatcherMu.Lock()
	defer dispatcherMu.Unlock()
	svc := DefaultNoticeService()
	if svc == nil || rejectedNotices.latches[r] == nil {
		return
	}
	rejectedNotices.reconcile(svc, r)
}

// newRejectedProviderNotification builds the bell notice for a rejected provider.
func newRejectedProviderNotification(r rejectedProvider) *Notification {
	return newPushNotice(
		fmt.Sprintf("Push provider not started: %s", r.name),
		fmt.Sprintf("%s is switched on, but its settings were rejected, so it sends no notifications. "+
			"Reason: %s. Correct it in Settings > Notifications > Channels or in config.yaml.", r.name, r.reason)).
		WithTitleKey(MsgPushProviderRejectedTitle, map[string]any{"provider": r.name}).
		WithMessageKey(MsgPushProviderRejectedMessage, map[string]any{
			"provider": r.name,
			"reason":   r.reason,
		})
}

// providerNoticeKey identifies a configured provider by its name and addresses. It
// does not use the deduplicated name, which depends on the other providers.
func providerNoticeKey(pc *conf.PushProviderConfig) string {
	parts := make([]string, 0, 1+len(pc.URLs)+len(pc.Endpoints))
	parts = append(parts, pc.Name)
	parts = append(parts, pc.URLs...)
	for i := range pc.Endpoints {
		parts = append(parts, pc.Endpoints[i].URL)
	}
	return strings.Join(parts, noticeKeySeparator)
}

// notifyUnfollowedRedirect raises a bell notice the first time a message of a
// provider is answered with a redirect that is not followed. It reports an
// event, so it is raised once per configuration and process and never cleared.
func notifyUnfollowedRedirect(ep *enhancedProvider) {
	svc := DefaultNoticeService()
	if svc == nil {
		return
	}
	if _, seen := redirectNoticed.LoadOrStore(ep.noticeKey, struct{}{}); seen {
		return
	}
	if err := svc.CreateWithMetadata(newMessageRedirectedNotification(ep.prov.GetName())); err != nil {
		redirectNoticed.Delete(ep.noticeKey) // the next refused redirect tries again
		GetLogger().Warn("failed to raise push redirect notification",
			logger.String("provider", ep.name),
			logger.Error(err))
	}
}

// newMessageRedirectedNotification builds the bell notice for a refused redirect.
func newMessageRedirectedNotification(provider string) *Notification {
	params := map[string]any{"provider": provider}
	return newPushNotice(
		fmt.Sprintf("Push message redirected: %s", provider),
		fmt.Sprintf("The server for %s answered with a redirect that is not followed, so the message may not have arrived. "+
			"Enter the final address in Settings > Notifications > Channels. "+
			"If messages still arrive, you can delete this notice.", provider)).
		WithTitleKey(MsgPushMessageRedirectedTitle, params).
		WithMessageKey(MsgPushMessageRedirectedMessage, params)
}

// newPushNotice returns a warning about push notifications for the bell only:
// the push providers it is about may not work.
func newPushNotice(title, message string) *Notification {
	return NewNotification(TypeWarning, PriorityHigh, title, message).
		WithComponent(ComponentPush).
		WithDeliveryTarget(DeliveryTargetBell)
}
