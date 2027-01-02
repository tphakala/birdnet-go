package privacy

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestRedactLabelUserinfo pins the behaviour of the label sanitizer against the
// shapes a user-chosen audio source name can take, including the ones url.Parse
// reads wrongly and the ones a plain "redact to the last @" rule destroys.
func TestRedactLabelUserinfo(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, in, want string }{
		// Ordinary names are never touched.
		{"plain name", "Backyard feeder", "Backyard feeder"},
		{"name with an at sign", "Feeder @ Backyard", "Feeder @ Backyard"},
		{"name with a colon", "Cam 1: north gate", "Cam 1: north gate"},
		{"bare at sign", "@", "@"},
		{"empty", "", ""},

		// Credentials in a well-formed URL.
		{"credentials", "rtsp://user:pass@192.168.1.5:554/stream", "rtsp://[REDACTED]@192.168.1.5:554/stream"},
		{"any scheme", "ftp://user:pass@host/x", "ftp://[REDACTED]@host/x"},
		{"user without password", "rtsp://user@host/x", "rtsp://[REDACTED]@host/x"},
		{"password with a slash", "rtsp://user:123/pw@192.168.1.5/stream", "rtsp://[REDACTED]@192.168.1.5/stream"},
		{"password with an at sign", "rtsp://admin:p@ss@192.168.1.5/stream", "rtsp://[REDACTED]@192.168.1.5/stream"},
		{"malformed escape in password", "rtsp://user:p%zz@host/stream", "rtsp://[REDACTED]@host/stream"},
		{"scheme relative", "//user:pass@host/stream", "//[REDACTED]@host/stream"},
		{"already redacted", "rtsp://[REDACTED]@192.168.1.5/stream", "rtsp://[REDACTED]@192.168.1.5/stream"},

		// Credentials with no scheme marker, which is what a partial paste looks
		// like. The ":" of a user:password pair is what tells these from a name.
		{"scheme-less credentials", "admin:S3cret@192.168.1.5/stream", "[REDACTED]@192.168.1.5/stream"},
		{"opaque scheme", "rtsp:admin:pw@192.168.1.5/stream", "[REDACTED]@192.168.1.5/stream"},

		// Credentials later in the label, past a query, a fragment or a space.
		{"credentials in a query", "rtsp://cam/live?backup=rtsp://admin:S3cret@10.0.0.9/live", "rtsp://cam/live?backup=rtsp://[REDACTED]@10.0.0.9/live"},
		{"credentials in a fragment", "rtsp://cam#admin:S3cret@host", "rtsp://cam#[REDACTED]@host"},
		{"second url after a space", "http://a/b rtsp://admin:S3cret@cam/x", "http://a/b rtsp://[REDACTED]@cam/x"},
		{"scheme relative then credentials", "//cam/live rtsp://admin:S3cret@10.0.0.9/live", "//cam/live rtsp://[REDACTED]@10.0.0.9/live"},
		{"leading space keeps the scheme", " rtsp://user:pass@host/x", " rtsp://[REDACTED]@host/x"},

		// Credentials truncated before the "@" by a name-length cap.
		{"truncated password", "rtsp://admin:0123456789012345678901234567890123456789012345678", "rtsp://[REDACTED]"},
		{"truncated word password", "rtsp://admin:S3cretPassw", "rtsp://[REDACTED]"},

		// Credential-free URLs keep every part that identifies the source.
		{"url without credentials", "RTSP://192.168.1.5:554/Stream", "RTSP://192.168.1.5:554/Stream"},
		{"at sign in the path", "rtsp://camera-one/live@main", "rtsp://camera-one/live@main"},
		{"url inside a name", "Cam @ gate (rtsp://192.168.1.5:554/s)", "Cam @ gate (rtsp://192.168.1.5:554/s)"},
		{"at sign in a query value", "https://cam.local:8080/live?user=a@b", "https://cam.local:8080/live?user=a@b"},
		{"ipv6 host with port", "rtsp://[2001:db8::1]:554/live", "rtsp://[2001:db8::1]:554/live"},
		{"ipv6 host without port", "rtsp://[2001:db8::1]/live", "rtsp://[2001:db8::1]/live"},

		// Ambiguous: a port with an "@" in the path is shaped exactly like a
		// password holding a raw "/", so it is redacted.
		{"port then at sign in the path", "rtsp://cam:554/live@main", "rtsp://[REDACTED]@main"},
		{"port then at sign in a query", "https://cam.local:8080?user=a@b", "https://[REDACTED]@b"},

		// An unencoded "?" or "#" inside the password cuts the credentials in
		// two. The half after the cut must not survive.
		{"hash in the password", "rtsp://admin:P#ssw0rd@cam/live", "rtsp://[REDACTED]@cam/live"},
		{"question mark in the password", "rtsp://admin:P?ssw0rd@cam/live", "rtsp://[REDACTED]@cam/live"},
		{"digits before a hash in the password", "rtsp://admin:12#secret@cam", "rtsp://[REDACTED]@cam"},
		{"hash in a scheme-less password", "admin:P#ssw0rd@cam/live", "[REDACTED]@cam/live"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, RedactLabelUserinfo(tt.in))
		})
	}
}

// TestRedactLabelUserinfoIdempotent checks a second pass changes nothing, so a
// label that travels through two notification paths is not redacted twice.
func TestRedactLabelUserinfoIdempotent(t *testing.T) {
	t.Parallel()
	for _, in := range []string{
		"rtsp://user:pass@host/x", "admin:S3cret@host/x", "Feeder @ Backyard",
		"rtsp://cam/live?backup=rtsp://a:b@h/l", "rtsp://admin:S3cretPassw",
	} {
		once := RedactLabelUserinfo(in)
		assert.Equal(t, once, RedactLabelUserinfo(once), "second pass changed %q", in)
	}
}

// TestRedactLabelUserinfoNeverLeaksSecret is a property check over the shapes a
// pasted connection string can take: the password must never survive.
func TestRedactLabelUserinfoNeverLeaksSecret(t *testing.T) {
	t.Parallel()
	const secret = "S3cretPassw0rd"
	labels := []string{
		"rtsp://admin:" + secret + "@host/live",
		"rtsp://admin:" + secret + "@host:554/live",
		"//admin:" + secret + "@host/live",
		"admin:" + secret + "@host/live",
		"rtsp:admin:" + secret + "@host/live",
		"rtsp://admin:" + secret + "/x@host/live",
		"rtsp://admin:p@" + secret + "@host/live",
		"RTSP://ADMIN:" + secret + "@HOST/LIVE",
		"Cam (rtsp://admin:" + secret + "@host/live)",
		"rtsp://cam/live?b=rtsp://admin:" + secret + "@host/live",
		"rtsp://cam#admin:" + secret + "@host",
		"cam rtsp://admin:" + secret + "@host/live",
		"rtsp://admin:" + secret,
		"rtsp://admin:" + secret + "@[2001:db8::1]:554/live",
		"rtsp://admin:P#" + secret + "@host/live",
		"rtsp://admin:12?" + secret + "@host",
		"rtsp://admin:" + secret + "#more@host/live",
		"admin:P#" + secret + "@host/live",
	}
	for _, in := range labels {
		got := RedactLabelUserinfo(in)
		assert.NotContains(t, got, secret, "password survived in %q -> %q", in, got)
		assert.Contains(t, got, RedactedMarker, "no marker for %q -> %q", in, got)
	}
}
