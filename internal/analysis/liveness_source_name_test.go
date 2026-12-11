package analysis

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSanitizeLivenessLabel(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, in, want string }{
		{"ordinary name", "Backyard feeder", "Backyard feeder"},
		{"name with an at sign", "Feeder @ Backyard", "Feeder @ Backyard"},
		{"credentials stripped", "rtsp://user:pass@192.168.1.5:554/stream", "rtsp://[REDACTED]@192.168.1.5:554/stream"},
		{"credentials stripped whatever the scheme", "ftp://user:pass@host/x", "ftp://[REDACTED]@host/x"},
		{"password with a slash", "rtsp://user:123/pw@192.168.1.5/stream", "rtsp://[REDACTED]@192.168.1.5/stream"},
		{"password with an at sign", "rtsp://admin:p@ss@192.168.1.5/stream", "rtsp://[REDACTED]@192.168.1.5/stream"},
		{"malformed escape in password", "rtsp://user:p%zz@host/stream", "rtsp://[REDACTED]@host/stream"},
		{"scheme-relative", "//user:pass@host/stream", "//[REDACTED]@host/stream"},
		{"url without credentials kept verbatim", "RTSP://192.168.1.5:554/Stream", "RTSP://192.168.1.5:554/Stream"},
		{"already redacted", "rtsp://[REDACTED]@192.168.1.5/stream", "rtsp://[REDACTED]@192.168.1.5/stream"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, sanitizeLivenessLabel(tt.in))
		})
	}
}
