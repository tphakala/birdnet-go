package notification

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/errors"
)

const (
	testRejectedSMTPName = "test-smtp"
	testSMTPURLPrefix    = "smtp://user:fake-smtp-password@smtp.example.com:587/"

	testSMTPURLBadRecipient = testSMTPURLPrefix + "?from=sender@example.com&to=root"
	testSMTPURLBadSender    = testSMTPURLPrefix + "?from=root&to=recipient@example.com"
	testSMTPURLValid        = testSMTPURLPrefix + "?from=sender@example.com&to=recipient@example.com"
)

// testBusyEvents is the rate limit of installBusyService.
const testBusyEvents = 5

// installBusyService installs an isolated service whose rate limit is used up
// until after the first notice retry.
func installBusyService(t *testing.T) *Service {
	t.Helper()
	config := DefaultServiceConfig()
	config.RateLimitMaxEvents = testBusyEvents
	config.RateLimitWindow = persistentNoticeRetryBaseDelay * 3 / 2
	svc := NewService(config)
	installIsolatedService(t, svc)
	for range testBusyEvents {
		_, err := svc.Create(TypeInfo, PriorityLow, "Other", "Uses up the rate limit")
		require.NoError(t, err)
	}
	return svc
}

// requirePushNotices returns the push notices in the bell and requires their
// raw count, so a duplicate cannot hide behind an equal title.
func requirePushNotices(t *testing.T, svc *Service, count int) []*Notification {
	t.Helper()
	notices, err := svc.List(&FilterOptions{Component: ComponentPush})
	require.NoError(t, err)
	require.Len(t, notices, count)
	return notices
}

// noticeFor returns the notice of the named provider.
func noticeFor(t *testing.T, notices []*Notification, provider string) *Notification {
	t.Helper()
	i := slices.IndexFunc(notices, func(n *Notification) bool {
		return n.MessageParams["provider"] == provider
	})
	require.GreaterOrEqual(t, i, 0, "no notice for provider %s", provider)
	return notices[i]
}

// TestRejectedProviderNotice_Lifecycle follows the bell notices of rejected push
// providers from startup through settings changes.
func TestRejectedProviderNotice_Lifecycle(t *testing.T) {
	// Not parallel: it uses the global service and dispatcher and t.Setenv.
	t.Setenv(testPushSecretUnsetEnv, "") // empty counts as missing
	svc := NewService(DefaultServiceConfig())
	installIsolatedService(t, svc)
	resetDispatcherState(t)

	ntfy := testShoutrrrConfig(testPushNtfyName, testPushNtfyURL)
	badSMTP := testShoutrrrConfig(testRejectedSMTPName, testSMTPURLBadRecipient)
	badWebhook := testBearerWebhookProvider(testPushWebhookName, true, "${"+testPushSecretUnsetEnv+"}")

	// Startup: only the rejected provider is reported, for the bell only.
	require.NoError(t, InitializePushFromConfig(pushSettings(ntfy, badSMTP)))
	first := requirePushNotices(t, svc, 1)[0]
	assert.Equal(t, TypeWarning, first.Type)
	assert.Equal(t, DeliveryTargetBell, first.DeliveryTarget)
	assert.Equal(t, MsgPushProviderRejectedTitle, first.TitleKey)
	assert.Equal(t, MsgPushProviderRejectedMessage, first.MessageKey)
	assert.Equal(t, testRejectedSMTPName, first.TitleParams["provider"])
	assert.Equal(t, testRejectedSMTPName, first.MessageParams["provider"])
	assert.Contains(t, first.MessageParams["reason"], "invalid e-mail address")

	// Same settings, then another order plus a second rejected provider: the
	// first notice stays as it is.
	require.NoError(t, ReconfigureFromSettings(pushSettings(ntfy, badSMTP)))
	assert.Equal(t, first.ID, requirePushNotices(t, svc, 1)[0].ID)
	require.NoError(t, ReconfigureFromSettings(pushSettings(badWebhook, badSMTP, ntfy)))
	assert.Equal(t, first.ID, noticeFor(t, requirePushNotices(t, svc, 2), testRejectedSMTPName).ID)

	// Another address with another reason replaces the notice.
	badSMTP.URLs = []string{testSMTPURLBadSender}
	require.NoError(t, ReconfigureFromSettings(pushSettings(badWebhook, badSMTP, ntfy)))
	replaced := noticeFor(t, requirePushNotices(t, svc, 2), testRejectedSMTPName)
	assert.NotEqual(t, first.MessageParams["reason"], replaced.MessageParams["reason"])

	// A notice deleted in the bell does not come back on a reload.
	require.NoError(t, svc.Delete(replaced.ID))
	require.NoError(t, ReconfigureFromSettings(pushSettings(badWebhook, badSMTP, ntfy)))
	webhookNotice := noticeFor(t, requirePushNotices(t, svc, 1), testPushWebhookName)

	// An edited address that is still rejected raises a new notice, also when the
	// reason is the same.
	badSMTP.URLs = []string{testSMTPURLBadSender + "&title=Birds"}
	badWebhook.Endpoints[0].URL += "/birds"
	require.NoError(t, ReconfigureFromSettings(pushSettings(badWebhook, badSMTP, ntfy)))
	edited := requirePushNotices(t, svc, 2)
	assert.Equal(t, replaced.MessageParams["reason"], noticeFor(t, edited, testRejectedSMTPName).MessageParams["reason"])
	assert.NotEqual(t, webhookNotice.ID, noticeFor(t, edited, testPushWebhookName).ID)
	webhookNotice = noticeFor(t, edited, testPushWebhookName)

	// Another reason at the same address replaces the notice too.
	badWebhook.Endpoints[0].Auth.Token = "${" + testPushSecretUnsetEnv + "_OTHER}"
	require.NoError(t, ReconfigureFromSettings(pushSettings(badWebhook, badSMTP, ntfy)))
	otherReason := noticeFor(t, requirePushNotices(t, svc, 2), testPushWebhookName)
	assert.NotEqual(t, webhookNotice.MessageParams["reason"], otherReason.MessageParams["reason"])
	webhookNotice = otherReason

	// Break the recipient again, then fix it: only its own notice goes.
	badSMTP.URLs = []string{testSMTPURLBadRecipient}
	require.NoError(t, ReconfigureFromSettings(pushSettings(badWebhook, badSMTP, ntfy)))
	requirePushNotices(t, svc, 2)
	waiting := rejectedNotices.current
	fixedSMTP := testShoutrrrConfig(testRejectedSMTPName, testSMTPURLValid)
	require.NoError(t, ReconfigureFromSettings(pushSettings(badWebhook, fixedSMTP, ntfy)))
	assert.Equal(t, webhookNotice.ID, requirePushNotices(t, svc, 1)[0].ID)

	// A retry that was already waiting for the lock when the provider was fixed
	// finds no latch and must do nothing.
	retryRejectedNotice(waiting[slices.IndexFunc(waiting, func(r rejectedProvider) bool { return r.name == testRejectedSMTPName })])
	requirePushNotices(t, svc, 1)

	// Push switched off clears the notices, switched on raises them again.
	off := pushSettings(badWebhook, ntfy)
	off.Notification.Push.Enabled = false
	require.NoError(t, ReconfigureFromSettings(off))
	requirePushNotices(t, svc, 0)
	require.NoError(t, ReconfigureFromSettings(pushSettings(badWebhook, ntfy)))
	requirePushNotices(t, svc, 1)
}

// TestRejectedProviderNotice_RetriesAfterFailedCreate verifies that notices
// refused by the notification rate limit at a busy startup still appear, also
// when every provider is rejected and the first retry is refused too.
func TestRejectedProviderNotice_RetriesAfterFailedCreate(t *testing.T) {
	// Not parallel: it uses the global service and dispatcher.
	synctest.Test(t, func(t *testing.T) { //nolint:thelper // synctest callback, not a test helper
		svc := installBusyService(t)
		resetDispatcherState(t)

		providers := make([]conf.PushProviderConfig, 0, testBusyEvents)
		for i := range testBusyEvents {
			providers = append(providers, testShoutrrrConfig(fmt.Sprintf("%s-%d", testRejectedSMTPName, i), testSMTPURLBadRecipient))
		}
		require.NoError(t, InitializePushFromConfig(pushSettings(providers...)))

		time.Sleep(persistentNoticeRetryBaseDelay + time.Second) // instant with synctest
		synctest.Wait()
		requirePushNotices(t, svc, 0)

		time.Sleep(2 * persistentNoticeRetryBaseDelay) // the delay doubles
		synctest.Wait()
		requirePushNotices(t, svc, len(providers))
	})
}

// TestRejectedProviderNotice_WaitsForService verifies that a provider rejected
// before the notification service exists is reported by the next sync.
func TestRejectedProviderNotice_WaitsForService(t *testing.T) {
	// Not parallel: it uses the global service and dispatcher.
	mu.Lock()
	prev := instance
	instance = nil
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		instance = prev
		mu.Unlock()
	})
	resetDispatcherState(t)
	settings := pushSettings(testShoutrrrConfig(testRejectedSMTPName, testSMTPURLBadRecipient))

	require.NoError(t, InitializePushFromConfig(settings))

	svc := NewService(DefaultServiceConfig())
	installIsolatedService(t, svc)
	require.NoError(t, ReconfigureFromSettings(settings))
	requirePushNotices(t, svc, 1)
}

// TestUnfollowedRedirectNotice_RaisedOncePerConfiguration verifies that a
// refused redirect is reported once for a provider configuration, also after a
// reload, and not at all for a send that outlives its configuration. A notice
// that could not be created is not counted as reported.
func TestUnfollowedRedirectNotice_RaisedOncePerConfiguration(t *testing.T) {
	// Not parallel: it uses the global service and the global notice keys.
	busySvc := installBusyService(t)
	resetDispatcherState(t)

	refused := &fakeProvider{
		name:    testPushNtfyName,
		enabled: true,
		sendFunc: func(context.Context, *Notification) error {
			return &url.Error{Op: http.MethodPost, URL: testPushWebhookURL, Err: errors.NewStd(shoutrrrRedirectRefused + ": other host")}
		},
	}
	settings := pushSettings(testShoutrrrConfig(testPushNtfyName, testPushNtfyURL))
	d := &pushDispatcher{log: GetLogger(), maxRetries: testMaxRetries, retryDelay: testRetryDelay}
	// rebuild returns the provider as a reload builds it, with a sender whose
	// server redirects.
	rebuild := func() *enhancedProvider {
		built, rejected := d.initializeEnhancedProviders(settings, nil)
		require.Empty(t, rejected)
		require.Len(t, built, 1)
		built[0].prov = refused
		return &built[0]
	}
	notif := NewNotification(TypeDetection, PriorityHigh, "Title", "Message")

	d.retryLoop(t.Context(), notif, rebuild())
	requirePushNotices(t, busySvc, 0)

	svc := NewService(DefaultServiceConfig())
	installIsolatedService(t, svc)
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	d.retryLoop(stopped, notif, rebuild())
	requirePushNotices(t, svc, 0)

	ep := rebuild()
	d.retryLoop(t.Context(), notif, ep)
	d.retryLoop(t.Context(), notif, ep)
	d.retryLoop(t.Context(), notif, rebuild())

	notice := requirePushNotices(t, svc, 1)[0]
	assert.Equal(t, TypeWarning, notice.Type)
	assert.Equal(t, DeliveryTargetBell, notice.DeliveryTarget)
	assert.Equal(t, MsgPushMessageRedirectedTitle, notice.TitleKey)
	assert.Equal(t, MsgPushMessageRedirectedMessage, notice.MessageKey)
	assert.Equal(t, testPushNtfyName, notice.MessageParams["provider"])

	// Another address is another configuration.
	settings.Notification.Push.Providers[0].URLs = []string{testPushNtfyURL + "-2"}
	d.retryLoop(t.Context(), notif, rebuild())
	requirePushNotices(t, svc, 2)
}
