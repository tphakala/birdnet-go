// label_files_test.go contains comprehensive unit tests for validating label files for different locales.
//
// These tests validate:
// 1. Loading of all label files in the V2.4 directory for each supported locale
// 2. Line count and format validation: each file has exactly GetExpectedLinesV24() (6522)
// lines in the scientific_name_common_name format
// 3. Error handling for unsupported models/locales
// 4. Filename generation validation
//
// Scientific names are not compared across locales: the files are not identical in
// that column (en-us has Lichmera limbata on the line where zh has Lichmera indistincta).
package classifier

import (
	"fmt"
	"path"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
)

// Note: GetExpectedLinesV24() function is defined in label_files.go

// Mock logger for testing
type testLogger struct {
	logs []string
}

func (tl *testLogger) Debug(format string, v ...any) {
	// Store debug messages for test verification if needed
	tl.logs = append(tl.logs, fmt.Sprintf(format, v...))
}

func TestLoadAllV24LabelFiles(t *testing.T) {
	modelVersion := BirdNET_V2_4

	// Test each locale code in the mapping
	for localeCode, fileLocale := range conf.LocaleCodeMapping {
		t.Run(localeCode, func(t *testing.T) {
			t.Parallel()
			logger := &testLogger{}

			// Test loading the label file
			data, err := GetLabelFileDataWithLogger(modelVersion, localeCode, logger)
			require.NoError(t, err, "Failed to load label file for locale %s", localeCode)
			require.NotEmpty(t, data, "Label file for locale %s is empty", localeCode)

			// Verify file content is not binary (should be text)
			assert.True(t, isValidTextContent(data), "Label file for locale %s contains non-text content", localeCode)

			// Test that we can get the filename without error
			filename, err := conf.GetLabelFilename(modelVersion, localeCode)
			require.NoError(t, err, "Failed to get filename for locale %s", localeCode)

			// conf.GetLabelFilename returns an embed.FS path, which always uses
			// forward slashes. Build the expected value with path.Join (not
			// filepath.Join) so it does not become V2.4\... on Windows.
			expectedPattern := path.Join("V2.4", "BirdNET_GLOBAL_6K_V2.4_Labels_"+fileLocale+".txt")
			assert.Equal(t, expectedPattern, filename, "Unexpected filename for locale %s", localeCode)
		})
	}
}

func TestValidateV24LabelFileFormat(t *testing.T) {
	modelVersion := BirdNET_V2_4

	for localeCode := range conf.LocaleCodeMapping {
		t.Run(localeCode, func(t *testing.T) {
			t.Parallel()
			data, err := GetLabelFileData(modelVersion, localeCode)
			require.NoError(t, err, "Failed to load label file for locale %s", localeCode)

			lines := strings.Split(string(data), "\n")
			nonEmptyLines := 0

			for i, line := range lines {
				line = strings.TrimSpace(line)
				if line == "" {
					continue // Skip empty lines
				}

				nonEmptyLines++

				// Validate that line is not too short
				assert.GreaterOrEqual(t, len(line), 5, "Line %d in %s locale file is too short: %s", i+1, localeCode, line)

				// Check for proper scientific name format (should split into exactly two parts)
				parts := strings.SplitN(line, "_", 2)
				if !assert.Len(t, parts, 2, "Line %d in %s locale file is malformed (should have exactly one underscore): %s", i+1, localeCode, line) {
					continue
				}

				scientificName := parts[0]
				if scientificName != "" {
					assert.True(t, isFirstRuneUpperCase(scientificName), "Line %d in %s locale file has invalid scientific name format: %s", i+1, localeCode, scientificName)
				}
			}

			// Validate total line count matches expected
			expectedLines := GetExpectedLinesV24()
			assert.Equal(t, expectedLines, nonEmptyLines, "Locale %s has wrong non-empty line count", localeCode)
		})
	}
}

func TestLabelFileDataErrors(t *testing.T) {
	// Test unsupported model version
	_, err := GetLabelFileData("INVALID_MODEL", "en-us")
	require.Error(t, err, "Expected error for unsupported model version")

	// Test unsupported locale (should fall back to default)
	data, err := GetLabelFileData(BirdNET_V2_4, "invalid-locale")
	require.NoError(t, err, "Expected fallback for invalid locale")
	assert.NotEmpty(t, data, "Expected fallback data for invalid locale")
}

func TestGetLabelFilename(t *testing.T) {
	testCases := []struct {
		modelVersion string
		localeCode   string
		expected     string
		expectError  bool
	}{
		{
			modelVersion: BirdNET_V2_4,
			localeCode:   "en-us",
			expected:     path.Join("V2.4", "BirdNET_GLOBAL_6K_V2.4_Labels_en_us.txt"),
			expectError:  false,
		},
		{
			modelVersion: BirdNET_V2_4,
			localeCode:   "de",
			expected:     path.Join("V2.4", "BirdNET_GLOBAL_6K_V2.4_Labels_de.txt"),
			expectError:  false,
		},
		{
			modelVersion: "INVALID_MODEL",
			localeCode:   "en-us",
			expected:     "",
			expectError:  true,
		},
		{
			modelVersion: BirdNET_V2_4,
			localeCode:   "invalid-locale",
			expected:     "",
			expectError:  true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.modelVersion+"_"+tc.localeCode, func(t *testing.T) {
			filename, err := conf.GetLabelFilename(tc.modelVersion, tc.localeCode)

			if tc.expectError {
				assert.Error(t, err, "Expected error for %s/%s", tc.modelVersion, tc.localeCode)
			} else {
				require.NoError(t, err, "Unexpected error for %s/%s", tc.modelVersion, tc.localeCode)
				assert.Equal(t, tc.expected, filename, "Unexpected filename")
			}
		})
	}
}

// Helper functions

// isValidTextContent checks if the data contains valid UTF-8 text content
func isValidTextContent(data []byte) bool {
	// Use utf8.Valid for proper UTF-8 validation
	return utf8.Valid(data)
}

// isFirstRuneUpperCase checks if the first rune of a string is uppercase using Unicode rules
func isFirstRuneUpperCase(s string) bool {
	if s == "" {
		return false
	}
	firstRune, _ := utf8.DecodeRuneInString(s)
	return unicode.IsUpper(firstRune)
}
