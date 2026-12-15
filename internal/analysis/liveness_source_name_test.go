package analysis

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestSanitizeLivenessLabel covers the liveness label contract: a name a user
// would actually type survives intact, and a pasted connection string never
// reaches a notification with its password. The exhaustive shape table lives
// with the helper, in internal/privacy.
func TestSanitizeLivenessLabel(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, in, want string }{
		{"ordinary name", "Backyard feeder", "Backyard feeder"},
		{"name with an at sign", "Feeder @ Backyard", "Feeder @ Backyard"},
		{"name with a colon", "Cam 1: north gate", "Cam 1: north gate"},
		{"credentials stripped", "rtsp://user:pass@192.168.1.5:554/stream", "rtsp://[REDACTED]@192.168.1.5:554/stream"},
		{"credentials stripped whatever the scheme", "ftp://user:pass@host/x", "ftp://[REDACTED]@host/x"},
		{"credentials without a scheme", "admin:S3cret@192.168.1.5/stream", "[REDACTED]@192.168.1.5/stream"},
		{"password with a slash", "rtsp://user:123/pw@192.168.1.5/stream", "rtsp://[REDACTED]@192.168.1.5/stream"},
		{"password with an at sign", "rtsp://admin:p@ss@192.168.1.5/stream", "rtsp://[REDACTED]@192.168.1.5/stream"},
		{"malformed escape in password", "rtsp://user:p%zz@host/stream", "rtsp://[REDACTED]@host/stream"},
		{"scheme-relative", "//user:pass@host/stream", "//[REDACTED]@host/stream"},
		{"credentials later in the label", "rtsp://cam/live?b=rtsp://a:S3cret@10.0.0.9/l", "rtsp://cam/live?b=rtsp://[REDACTED]@10.0.0.9/l"},
		{"url without credentials kept verbatim", "RTSP://192.168.1.5:554/Stream", "RTSP://192.168.1.5:554/Stream"},
		{"at sign in the path of a credential-free url", "rtsp://camera-one/live@main", "rtsp://camera-one/live@main"},
		{"url inside an ordinary name", "Cam @ gate (rtsp://192.168.1.5:554/s)", "Cam @ gate (rtsp://192.168.1.5:554/s)"},
		{"port before an at sign in the path is ambiguous", "rtsp://cam:554/live@main", "rtsp://[REDACTED]@main"},
		{"already redacted", "rtsp://[REDACTED]@192.168.1.5/stream", "rtsp://[REDACTED]@192.168.1.5/stream"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, sanitizeLivenessLabel(tt.in))
		})
	}
}
