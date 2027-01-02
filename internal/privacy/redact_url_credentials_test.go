package privacy

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRedactURLCredentials(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, in, want string }{
		{"empty", "", ""},
		{"ordinary name", "Backyard feeder", "Backyard feeder"},
		{"name with an at sign", "Feeder @ Backyard", "Feeder @ Backyard"},
		{"name mentioning a url", "My camera: rtsp://cam.local/stream", "My camera: rtsp://cam.local/stream"},
		{"url without credentials kept verbatim", "RTSP://192.168.1.5:554/Stream", "RTSP://192.168.1.5:554/Stream"},

		// Userinfo, including the shapes url.Parse reads wrongly.
		{"userinfo", "rtsp://user:pass@192.168.1.5:554/stream", "rtsp://[REDACTED]@192.168.1.5:554/stream"},
		{"userinfo on any scheme", "ftp://user:pass@host/x", "ftp://[REDACTED]@host/x"},
		{"password with a slash", "rtsp://user:123/pw@192.168.1.5/stream", "rtsp://[REDACTED]@192.168.1.5/stream"},
		{"password with an at sign", "rtsp://admin:p@ss@192.168.1.5/stream", "rtsp://[REDACTED]@192.168.1.5/stream"},
		{"malformed percent escape", "rtsp://user:p%zz@host/stream", "rtsp://[REDACTED]@host/stream"},
		{"scheme-relative", "//user:pass@host/stream", "//[REDACTED]@host/stream"},

		// Credentials in the query, the form several camera CGI endpoints use.
		{
			"credential query parameters",
			"http://cam/cgi-bin/mjpg/video.cgi?user=admin&pwd=secret",
			"http://cam/cgi-bin/mjpg/video.cgi?user=[REDACTED]&pwd=[REDACTED]",
		},
		{
			"non-credential query parameters kept",
			"http://cam/video.cgi?channel=1&subtype=0",
			"http://cam/video.cgi?channel=1&subtype=0",
		},
		{
			"credential query parameter among others",
			"http://cam/video.cgi?channel=1&password=s3cr3t&subtype=0",
			"http://cam/video.cgi?channel=1&password=[REDACTED]&subtype=0",
		},
		{"query key case ignored", "http://cam/x?PassWord=s3cr3t", "http://cam/x?PassWord=[REDACTED]"},
		{"valueless query parameter", "http://cam/x?password&channel=1", "http://cam/x?password&channel=1"},
		{"userinfo and query together", "rtsp://u:p@cam/x?token=abc", "rtsp://[REDACTED]@cam/x?token=[REDACTED]"},

		// A name that wraps a URL in ordinary text keeps the text and the host:
		// only the credentials go.
		{
			"url inside a name",
			"Garden rtsp://admin:s3cret@cam.local/stream",
			"Garden rtsp://[REDACTED]@cam.local/stream",
		},
		{
			"url inside a name, text after",
			"Cam rtsp://u:p@h/s backup",
			"Cam rtsp://[REDACTED]@h/s backup",
		},
		{
			"spacing preserved",
			"Garden\t rtsp://admin:s3cret@cam.local/stream  ",
			"Garden\t rtsp://[REDACTED]@cam.local/stream  ",
		},
		{
			"credential-free url inside a name",
			"Front cam (rtsp://cam.local/stream)",
			"Front cam (rtsp://cam.local/stream)",
		},
		{
			"two urls, only the credentialed one redacted",
			"a rtsp://cam.local/s b rtsp://u:p@other/s",
			"a rtsp://cam.local/s b rtsp://[REDACTED]@other/s",
		},

		// Running it twice must not change the result.
		{"already redacted userinfo", "rtsp://[REDACTED]@192.168.1.5/stream", "rtsp://[REDACTED]@192.168.1.5/stream"},
		{"already redacted query", "http://cam/x?pwd=[REDACTED]", "http://cam/x?pwd=[REDACTED]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := RedactURLCredentials(tt.in)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, got, RedactURLCredentials(got), "redaction must be idempotent")
		})
	}
}

// A query parameter named like a credential must not leak its value even when
// the label is one url.Parse rejects.
func TestRedactURLCredentials_UnparseableWithQuery(t *testing.T) {
	t.Parallel()
	assert.Equal(t,
		"rtsp://[REDACTED]@host/s?pwd=[REDACTED]",
		RedactURLCredentials("rtsp://user:p%zz@host/s?pwd=secret"))
}
