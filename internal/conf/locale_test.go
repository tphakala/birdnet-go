package conf

import (
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDiscoverUILocales(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		fs       fstest.MapFS
		expected []string
	}{
		{
			name: "discovers locales from json files",
			fs: fstest.MapFS{
				"messages/en.json": &fstest.MapFile{Data: []byte("{}")},
				"messages/de.json": &fstest.MapFile{Data: []byte("{}")},
				"messages/fr.json": &fstest.MapFile{Data: []byte("{}")},
				"messages/sk.json": &fstest.MapFile{Data: []byte("{}")},
			},
			expected: []string{"de", "en", "fr", "sk"},
		},
		{
			name: "adds en when missing",
			fs: fstest.MapFS{
				"messages/de.json": &fstest.MapFile{Data: []byte("{}")},
				"messages/fr.json": &fstest.MapFile{Data: []byte("{}")},
			},
			expected: []string{"de", "en", "fr"},
		},
		{
			name: "ignores non-json files",
			fs: fstest.MapFS{
				"messages/en.json":    &fstest.MapFile{Data: []byte("{}")},
				"messages/README.md":  &fstest.MapFile{Data: []byte("readme")},
				"messages/.gitkeep":   &fstest.MapFile{Data: []byte("")},
				"messages/backup.bak": &fstest.MapFile{Data: []byte("")},
			},
			expected: []string{"en"},
		},
		{
			name: "ignores hidden json files",
			fs: fstest.MapFS{
				"messages/en.json":                          &fstest.MapFile{Data: []byte("{}")},
				"messages/fi.json":                          &fstest.MapFile{Data: []byte("{}")},
				"messages/.i18n-untranslated-baseline.json": &fstest.MapFile{Data: []byte("{}")},
			},
			expected: []string{"en", "fi"},
		},
		{
			name: "ignores directories inside messages",
			fs: fstest.MapFS{
				"messages/en.json":          &fstest.MapFile{Data: []byte("{}")},
				"messages/archive/old.json": &fstest.MapFile{Data: []byte("{}")},
			},
			expected: []string{"en"},
		},
		{
			name: "falls back to defaults when messages dir missing",
			fs:   fstest.MapFS{},
			expected: []string{
				"cs", "da", "de", "en", "es", "fi", "fr", "hu", "it", "ko", "lv", "nb", "nl", "pl", "pt", "sk", "sv",
			},
		},
		{
			name: "returns sorted locales",
			fs: fstest.MapFS{
				"messages/sk.json": &fstest.MapFile{Data: []byte("{}")},
				"messages/de.json": &fstest.MapFile{Data: []byte("{}")},
				"messages/en.json": &fstest.MapFile{Data: []byte("{}")},
				"messages/fr.json": &fstest.MapFile{Data: []byte("{}")},
				"messages/it.json": &fstest.MapFile{Data: []byte("{}")},
			},
			expected: []string{"de", "en", "fr", "it", "sk"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := DiscoverUILocales(tt.fs)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestSetValidUILocales(t *testing.T) {
	// Save original and restore after test
	original := ValidUILocales()
	t.Cleanup(func() {
		SetValidUILocales(original)
	})

	custom := []string{"en", "fi", "sk"}
	SetValidUILocales(custom)

	got := ValidUILocales()
	require.Equal(t, custom, got)

	// Verify returned slice is a copy (modifying it doesn't affect internal state)
	got[0] = "xx"
	assert.Equal(t, custom, ValidUILocales())
}

func TestValidUILocalesDefault(t *testing.T) {
	// Verify the default exactly matches the locale files that exist in
	// frontend/static/messages, so adding a locale without updating
	// defaultUILocales fails here.
	const frontendStaticDir = "../../frontend/static"
	_, err := os.Stat(filepath.Join(frontendStaticDir, "messages", "en.json"))
	require.NoError(t, err, "frontend/static/messages/en.json must exist")

	discovered := DiscoverUILocales(os.DirFS(frontendStaticDir))
	assert.ElementsMatch(t, discovered, defaultUILocales, "defaultUILocales must exactly match frontend/static/messages")
}

func TestUILocalesDiscovered(t *testing.T) {
	original := ValidUILocales()
	originalDiscovered := UILocalesDiscovered()
	t.Cleanup(func() {
		SetValidUILocales(original)
		validUILocalesMu.Lock()
		uiLocalesDiscovered = originalDiscovered
		validUILocalesMu.Unlock()
	})

	validUILocalesMu.Lock()
	uiLocalesDiscovered = false
	validUILocalesMu.Unlock()
	assert.False(t, UILocalesDiscovered(), "should be false before SetValidUILocales")

	SetValidUILocales([]string{"en", "hu"})
	assert.True(t, UILocalesDiscovered(), "should be true after SetValidUILocales")
}

// TestNormalizeLocale locks the contract callers depend on: the returned locale
// is always usable, including on the error path. classifier.NewBirdNET logs the
// error and keeps the returned value, so a future change that returned "" with an
// error would silently leave the app with no locale at all.
func TestNormalizeLocale(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "known code passes through", input: "fi", want: "fi"},
		{name: "region code passes through", input: "en-uk", want: "en-uk"},
		{name: "mixed case code is lowered", input: "PT-BR", want: "pt-br"},
		{name: "full name maps to code", input: "German", want: "de"},
		{name: "full name is case insensitive", input: "brazilian portuguese", want: "pt-br"},
		{name: "unsupported locale falls back", input: "en", want: DefaultFallbackLocale, wantErr: true},
		{name: "unknown locale falls back", input: "klingon", want: DefaultFallbackLocale, wantErr: true},
		{name: "original casing survives into the error", input: "Klingon", want: DefaultFallbackLocale, wantErr: true},
		{name: "empty locale falls back", input: "", want: DefaultFallbackLocale, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := NormalizeLocale(tt.input)
			if tt.wantErr {
				require.Error(t, err, "unsupported locale %q should report the fallback", tt.input)
				// Callers log this error, so it has to name the locale as the user
				// wrote it rather than a case-folded version of it.
				require.ErrorContains(t, err, tt.input)
			} else {
				require.NoError(t, err)
			}

			assert.Equal(t, tt.want, got)

			// Whatever comes back must be resolvable to a label file, error or not.
			_, labelErr := GetLabelFilename("BirdNET_V2.4", got)
			assert.NoError(t, labelErr, "returned locale %q must map to a label file", got)
		})
	}
}

// TestGetLabelFilename_UnsupportedInput pins that an unknown model version and a
// locale code outside LocaleCodeMapping are errors with no filename, rather than
// an empty or partial path.
func TestGetLabelFilename_UnsupportedInput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		modelVersion string
		localeCode   string
		wantInError  string
	}{
		{name: "unknown model version", modelVersion: "INVALID_MODEL", localeCode: "en-us", wantInError: "INVALID_MODEL"},
		{name: "unknown locale code", modelVersion: "BirdNET_V2.4", localeCode: "invalid-locale", wantInError: "invalid-locale"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			filename, err := GetLabelFilename(tt.modelVersion, tt.localeCode)
			require.Error(t, err)
			require.ErrorContains(t, err, tt.wantInError)
			assert.Empty(t, filename)
		})
	}
}
