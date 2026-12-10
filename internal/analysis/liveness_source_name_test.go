package analysis

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSanitizeLivenessLabel(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, in, want string }{
		{"ordinary name", "Backyard feeder", "Backyard feeder"},
		{"credentials stripped", "rtsp://user:pass@192.168.1.5:554/stream", "rtsp://192.168.1.5:554/stream"},
		{"unparseable url-like", "rtsp://user:p%zz@host/stream", livenessUnknownSourceLabel},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, sanitizeLivenessLabel(tt.in))
		})
	}
}
