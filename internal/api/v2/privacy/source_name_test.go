package privacy

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/tphakala/birdnet-go/internal/datastore/v2/entities"
)

func TestSourceName(t *testing.T) {
	t.Parallel()
	name := func(s string) *entities.AudioSource {
		return &entities.AudioSource{DisplayName: &s}
	}
	tests := []struct {
		name string
		src  *entities.AudioSource
		want string
	}{
		{"missing source", nil, "source-7"},
		{"nil display name", &entities.AudioSource{}, "source-7"},
		{"blank display name", name("   "), "source-7"},
		{"ordinary name", name("Backyard feeder"), "Backyard feeder"},
		{"name trimmed", name("  Backyard feeder  "), "Backyard feeder"},
		{"stream credentials", name("rtsp://u:p@cam/live"), "rtsp://[REDACTED]@cam/live"},
		// SanitizeStreamUrls matched only the stream protocols, so these two
		// reached API clients with their credentials intact.
		{"non-stream scheme", name("ftp://u:p@host/x"), "ftp://[REDACTED]@host/x"},
		{"credentials in the query", name("http://cam/video.cgi?user=admin&pwd=secret"), "http://cam/video.cgi?user=[REDACTED]&pwd=[REDACTED]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, sourceName(7, tt.src))
		})
	}
}
