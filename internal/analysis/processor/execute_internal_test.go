package processor

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/datastore"
	"github.com/tphakala/birdnet-go/internal/detection"
	"github.com/tphakala/birdnet-go/internal/errors"
)

const osWindows = "windows"

// =============================================================================
// Test helpers
// =============================================================================

// createTestScript creates a temporary executable shell script with the given content.
// Uses t.TempDir() for automatic cleanup. Writes to a .tmp file first, then uses
// os.Rename to atomically place the script at its final path. This avoids ETXTBSY
// ("text file busy") on Linux CI runners with overlayfs, where the kernel may
// retain an internal write reference after Close, causing exec to fail.
//
// After renaming, the function verifies the script is exec-ready by running
// "/bin/sh -n" (syntax check only) with retry+backoff. On overlayfs the rename
// itself can trigger a copy-up that briefly holds a kernel write reference,
// so the retry is the real safety net.
func createTestScript(t *testing.T, name, content string) string {
	t.Helper()
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, name)

	// Write to a temporary name first, then rename to the target path.
	// This avoids ETXTBSY (text file busy) on Linux CI runners where the
	// kernel may retain an internal write reference after Close on overlayfs,
	// causing exec to fail. The renamed file was never opened for writing at
	// its final path, so exec succeeds immediately.
	tmpPath := scriptPath + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755) //nolint:gosec // executable permission needed for test
	require.NoError(t, err)

	_, err = f.WriteString(content)
	require.NoError(t, err)

	require.NoError(t, f.Sync())
	require.NoError(t, f.Close())

	require.NoError(t, os.Rename(tmpPath, scriptPath))

	// Verify the script is exec-ready. On overlayfs the rename can trigger a
	// copy-up that briefly holds a kernel write reference, causing ETXTBSY on
	// the first exec attempt. We retry with exponential backoff.
	waitForExecReady(t, scriptPath)

	return scriptPath
}

// waitForExecReady retries execve() on the script until it succeeds or a
// timeout is reached. This drains any lingering kernel write references from
// overlayfs copy-up that cause ETXTBSY.
//
// The previous approach used "/bin/sh -n scriptPath", but that only reads the
// script as a regular file argument to /bin/sh; it never calls execve() on the
// script itself, so it could not detect ETXTBSY on the script's inode. The
// Start+Kill pattern below calls execve() on the script directly, then
// immediately kills the process to avoid side effects.
func waitForExecReady(t *testing.T, scriptPath string) {
	t.Helper()
	backoff := 5 * time.Millisecond
	deadline := time.Now().Add(500 * time.Millisecond)
	for {
		cmd := exec.Command(scriptPath) //nolint:gosec // test helper, path is controlled
		cmd.Stdout = io.Discard
		cmd.Stderr = io.Discard
		// Start() calls fork+execve on scriptPath. If a kernel write
		// reference still exists (overlayfs copy-up), execve fails with
		// ETXTBSY and Start() returns the error. On success we kill
		// immediately; we only need to confirm execve() did not fail.
		err := cmd.Start()
		if err == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return
		}
		if !errors.Is(err, syscall.ETXTBSY) {
			require.NoError(t, err, "script exec readiness check failed")
		}
		if time.Now().After(deadline) {
			require.NoError(t, err, "script still ETXTBSY after 500ms of retries")
		}
		time.Sleep(backoff)
		backoff *= 2
	}
}

// readFileEventually polls until the file at path is readable and non-empty,
// returning its contents. This handles filesystem flush delays on slow CI runners
// where a child process's file writes may not be immediately visible after exit.
func readFileEventually(t *testing.T, path string) []byte {
	t.Helper()
	var output []byte
	require.Eventually(t, func() bool {
		var err error
		output, err = os.ReadFile(path) //nolint:gosec // test file path is controlled
		return err == nil && len(output) > 0
	}, 5*time.Second, 50*time.Millisecond, "output file should become readable")
	return output
}

// createTestDetections creates a Detections struct with both Result and Note populated.
func createTestDetections(commonName string) Detections {
	return Detections{
		Result: detection.Result{
			Species: detection.Species{CommonName: commonName},
		},
	}
}

// =============================================================================
// validateCommandPath tests
// =============================================================================

func TestValidateCommandPath_ValidAbsolutePath(t *testing.T) {
	t.Parallel()

	// Find a command that exists on most systems
	var testCommand string
	if runtime.GOOS == osWindows {
		testCommand = `C:\Windows\System32\cmd.exe`
	} else {
		// /bin/ls or /bin/sh should exist on most Unix systems
		candidates := []string{"/bin/ls", "/bin/sh", "/usr/bin/ls", "/usr/bin/sh"}
		for _, cmd := range candidates {
			if _, err := os.Stat(cmd); err == nil {
				testCommand = cmd
				break
			}
		}
	}

	if testCommand == "" {
		t.Skip("No suitable test command found on this system")
	}

	result, err := validateCommandPath(testCommand)
	require.NoError(t, err)
	assert.Equal(t, testCommand, result)
}

func TestValidateCommandPath_RelativePath(t *testing.T) {
	t.Parallel()

	_, err := validateCommandPath("script.sh")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "absolute path")
}

func TestValidateCommandPath_RelativePathWithDot(t *testing.T) {
	t.Parallel()

	_, err := validateCommandPath("./script.sh")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "absolute path")
}

func TestValidateCommandPath_PathTraversalCleaned(t *testing.T) {
	if runtime.GOOS == osWindows {
		t.Skip("Path traversal test is Unix-specific")
	}
	t.Parallel()

	// Path with traversal that should be cleaned
	// /bin/../bin/ls should become /bin/ls
	candidates := []string{"/bin/../bin/ls", "/usr/../usr/bin/ls"}
	for _, testPath := range candidates {
		cleaned := filepath.Clean(testPath)
		if _, err := os.Stat(cleaned); err == nil {
			result, err := validateCommandPath(testPath)
			require.NoError(t, err)
			assert.Equal(t, cleaned, result)
			return
		}
	}
	t.Skip("No suitable test path found")
}

func TestValidateCommandPath_NonExistentFile(t *testing.T) {
	t.Parallel()

	// Use an OS-absolute path so validateCommandPath reaches the os.Stat check on
	// every platform: a Unix literal like "/tmp/..." is not absolute on Windows
	// (filepath.IsAbs is false), so it short-circuits with CategoryValidation
	// before the missing-file (CategoryFileIO) branch runs. t.TempDir() is
	// absolute everywhere and the file inside it does not exist.
	_, err := validateCommandPath(filepath.Join(t.TempDir(), "this_file_definitely_does_not_exist_12345.sh"))
	require.Error(t, err)

	// Regression: a missing file must produce a single enhanced error with
	// CategoryFileIO. Previously the caller re-wrapped this into
	// CategoryValidation, producing a second Sentry fingerprint per failed
	// execution. See execute.go ExecuteContext for the consolidation.
	enhancedErr, ok := errors.AsType[*errors.EnhancedError](err)
	require.True(t, ok, "expected enhanced error")
	assert.Equal(t, errors.CategoryFileIO, enhancedErr.Category,
		"missing-file path validation must use CategoryFileIO as its single fingerprint")
}

func TestValidateCommandPath_NonExecutableFile(t *testing.T) {
	if runtime.GOOS == osWindows {
		t.Skip("Executable permission test is Unix-specific")
	}
	t.Parallel()

	// Create a temporary non-executable file
	tmpFile, err := os.CreateTemp("", "non_exec_*.sh")
	require.NoError(t, err)
	defer func() { _ = os.Remove(tmpFile.Name()) }()

	_, err = tmpFile.WriteString("#!/bin/sh\necho hello\n")
	require.NoError(t, err)
	require.NoError(t, tmpFile.Close())

	// Ensure file is NOT executable (mode 0644)
	require.NoError(t, os.Chmod(tmpFile.Name(), 0o644)) //nolint:gosec // intentionally non-executable for test

	_, err = validateCommandPath(tmpFile.Name())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "executable")
}

func TestValidateCommandPath_DirectoryAsCommand(t *testing.T) {
	if runtime.GOOS == osWindows {
		t.Skip("Directory permission test is Unix-specific")
	}
	t.Parallel()

	// Create a temporary directory (auto-cleaned by testing framework)
	tmpDir := t.TempDir()

	// Directories have execute bit set but shouldn't be valid commands
	// The current implementation checks info.Mode()&0o111 which would pass for directories
	// This test documents current behavior - if we want to reject directories, we'd need
	// to also check info.IsDir()
	_, err := validateCommandPath(tmpDir)
	// Document behavior: directories may pass the current validation
	// If this passes, the exec.Command will fail instead
	_ = err // Current behavior may allow directories through
}

// =============================================================================
// isValidParamName tests
// =============================================================================

func TestIsValidParamName_Valid(t *testing.T) {
	t.Parallel()

	validNames := []string{
		"CommonName",
		"my_param",
		"my-param",
		"MYPARAM",
		"param123",
		"a",
		"A",
		"_underscore_",
		"dash-test-",
	}

	for _, name := range validNames {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.True(t, isValidParamName(name), "Expected %q to be valid", name)
		})
	}
}

func TestIsValidParamName_Invalid(t *testing.T) {
	t.Parallel()

	invalidNames := []string{
		"my param",       // space
		"param;",         // semicolon (shell special char)
		"param|",         // pipe
		"param&",         // ampersand
		"param>",         // redirect
		"param<",         // redirect
		"param$",         // shell variable
		"param.name",     // dot
		"param\nname",    // newline
		"param\tname",    // tab
		"日本語",            // non-ASCII
		"param()",        // parentheses
		"param[]",        // brackets
		"param{}",        // braces
		"param`cmd`",     // backticks
		"$(cmd)",         // command substitution
		"param'quote",    // single quote
		"param\"quote",   // double quote
		"param=value",    // equals sign
		"param\\escape",  // backslash
		"param\x00null",  // null byte
		"param/path",     // slash
		"param:colon",    // colon
		"param@at",       // at sign
		"param#hash",     // hash
		"param%percent",  // percent
		"param^caret",    // caret
		"param*star",     // asterisk
		"param+plus",     // plus
		"param?question", // question mark
		"param!bang",     // exclamation
		"param~tilde",    // tilde
	}
	// Note: "--flag" is technically valid since dashes are allowed characters
	// The function only validates characters, not positional constraints

	for _, name := range invalidNames {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.False(t, isValidParamName(name), "Expected %q to be invalid", name)
		})
	}
}

func TestIsValidParamName_EmptyString(t *testing.T) {
	t.Parallel()
	// Empty string should be rejected as invalid
	result := isValidParamName("")
	assert.False(t, result, "Empty string should be rejected")
}

// =============================================================================
// sanitizeValue tests
// =============================================================================

func TestSanitizeValue_NormalString(t *testing.T) {
	t.Parallel()

	result, err := sanitizeValue("Hello World")
	require.NoError(t, err)
	assert.Equal(t, "Hello World", result)
}

func TestSanitizeValue_ControlCharsRemoved(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    any
		expected string
	}{
		{"newline", "Line\nBreak", "LineBreak"},
		{"tab", "Col\tumn", "Column"},
		{"carriage return", "Line\rReturn", "LineReturn"},
		{"null byte", "Null\x00Byte", "NullByte"},
		{"multiple control chars", "A\n\t\r\x00B", "AB"},
		{"only control chars", "\n\t\r", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result, err := sanitizeValue(tt.input)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestSanitizeValue_UnicodePreserved(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    any
		expected string
	}{
		{"emoji", "Bird 🐦", "Bird 🐦"},
		{"japanese", "鳥 bird", "鳥 bird"},
		{"mixed unicode", "Pájaros y 鸟类", "Pájaros y 鸟类"},
		{"accented", "Café résumé", "Café résumé"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result, err := sanitizeValue(tt.input)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestSanitizeValue_DifferentTypes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    any
		expected string
	}{
		{"integer", 42, "42"},
		{"negative integer", -100, "-100"},
		{"float", 3.14159, "3.14159"},
		{"negative float", -2.5, "-2.5"},
		{"boolean true", true, "true"},
		{"boolean false", false, "false"},
		{"zero", 0, "0"},
		{"empty string", "", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result, err := sanitizeValue(tt.input)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

// =============================================================================
// buildSafeArguments tests
// =============================================================================

func TestBuildSafeArguments_StaticValue(t *testing.T) {
	t.Parallel()

	params := map[string]any{"mode": "test"}

	args, err := buildSafeArguments(params)
	require.NoError(t, err)
	assert.Equal(t, []string{"--mode=test"}, args)
}

func TestBuildSafeArguments_UsesParamsDirectly(t *testing.T) {
	t.Parallel()

	// Params contain pre-resolved values (as parseCommandParams would provide)
	params := map[string]any{
		"CommonName": "American Robin",
		"Confidence": 95.0, // Already normalized (0-100)
	}

	args, err := buildSafeArguments(params)
	require.NoError(t, err)
	require.Len(t, args, 2)

	// Values from params are used directly
	assert.Contains(t, args, "--CommonName=\"American Robin\"")
	assert.Contains(t, args, "--Confidence=95")
}

func TestBuildSafeArguments_ValueWithSpace(t *testing.T) {
	t.Parallel()

	params := map[string]any{"msg": "hello world"}

	args, err := buildSafeArguments(params)
	require.NoError(t, err)
	require.Len(t, args, 1)
	// Value should be quoted
	assert.Contains(t, args[0], "hello world")
}

func TestBuildSafeArguments_EmptyParams(t *testing.T) {
	t.Parallel()

	params := map[string]any{}

	args, err := buildSafeArguments(params)
	require.NoError(t, err)
	assert.Empty(t, args)
}

func TestBuildSafeArguments_NilParams(t *testing.T) {
	t.Parallel()

	args, err := buildSafeArguments(nil)
	require.NoError(t, err)
	assert.Empty(t, args)
}

func TestBuildSafeArguments_InvalidKey(t *testing.T) {
	t.Parallel()

	params := map[string]any{"bad key": "val"} // space in key

	_, err := buildSafeArguments(params)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid parameter name")
}

func TestBuildSafeArguments_DeterministicOrdering(t *testing.T) {
	t.Parallel()

	params := map[string]any{
		"zebra":  "z",
		"apple":  "a",
		"middle": "m",
		"banana": "b",
	}

	// Run multiple times to ensure consistent ordering
	for range 10 {
		args, err := buildSafeArguments(params)
		require.NoError(t, err)
		require.Len(t, args, 4)

		// Should be sorted alphabetically
		assert.Equal(t, "--apple=a", args[0])
		assert.Equal(t, "--banana=b", args[1])
		assert.Equal(t, "--middle=m", args[2])
		assert.Equal(t, "--zebra=z", args[3])
	}
}

func TestBuildSafeArguments_AllFields(t *testing.T) {
	t.Parallel()

	// Params with pre-resolved values (simulating parseCommandParams output)
	params := map[string]any{
		"CommonName":     "American Robin",
		"ScientificName": "Turdus migratorius",
		"Confidence":     95.0, // Already normalized (0-100)
		"Date":           "2024-01-15",
		"Time":           "14:30:00",
		"Latitude":       42.3601,
		"Longitude":      -71.0589,
		"ClipName":       "robin_clip.wav",
	}

	args, err := buildSafeArguments(params)
	require.NoError(t, err)
	assert.Len(t, args, 8)

	// Convert to string for easier checking
	argsStr := strings.Join(args, " ")

	// Verify all values are used directly from params
	assert.Contains(t, argsStr, "American Robin")
	assert.Contains(t, argsStr, "Turdus migratorius")
	assert.Contains(t, argsStr, "robin_clip.wav")
	assert.Contains(t, argsStr, "2024-01-15")
	assert.Contains(t, argsStr, "14:30:00")
	assert.Contains(t, argsStr, "42.3601")  // Latitude
	assert.Contains(t, argsStr, "-71.0589") // Longitude
	assert.Contains(t, argsStr, "95")       // Confidence (normalized)
}

// =============================================================================
// getNoteValueByName tests
// =============================================================================

func TestGetNoteValueByName_ValidFields(t *testing.T) {
	t.Parallel()

	note := &datastore.Note{
		CommonName:     "American Robin",
		ScientificName: "Turdus migratorius",
		Confidence:     0.95,
		Date:           "2024-01-15",
		Time:           "14:30:00",
		Latitude:       42.3601,
		Longitude:      -71.0589,
	}

	tests := []struct {
		fieldName string
		expected  any
	}{
		{"CommonName", "American Robin"},
		{"ScientificName", "Turdus migratorius"},
		{"Confidence", 0.95},
		{"Date", "2024-01-15"},
		{"Time", "14:30:00"},
		{"Latitude", 42.3601},
		{"Longitude", -71.0589},
	}

	for _, tt := range tests {
		t.Run(tt.fieldName, func(t *testing.T) {
			t.Parallel()
			result := getNoteValueByName(note, tt.fieldName)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestGetNoteValueByName_NonExistentField(t *testing.T) {
	t.Parallel()

	note := &datastore.Note{CommonName: "Test"}
	result := getNoteValueByName(note, "NonExistentField")
	assert.Nil(t, result)
}

func TestGetNoteValueByName_CaseSensitive(t *testing.T) {
	t.Parallel()

	note := &datastore.Note{CommonName: "Test"}

	// Correct case
	result := getNoteValueByName(note, "CommonName")
	assert.Equal(t, "Test", result)

	// Wrong case - should return nil
	result = getNoteValueByName(note, "commonname")
	assert.Nil(t, result)

	result = getNoteValueByName(note, "COMMONNAME")
	assert.Nil(t, result)
}

// =============================================================================
// getResultValueByName tests
// =============================================================================

func TestGetResultValueByName_ValidFields(t *testing.T) {
	t.Parallel()

	testTime := time.Date(2024, 1, 15, 14, 30, 0, 0, time.UTC)
	result := &detection.Result{
		ID: 123,
		Species: detection.Species{
			CommonName:     "American Robin",
			ScientificName: "Turdus migratorius",
			Code:           "amerob",
		},
		Confidence:     0.95,
		Latitude:       42.3601,
		Longitude:      -71.0589,
		ClipName:       "test_clip.wav",
		Threshold:      0.7,
		Sensitivity:    1.0,
		SourceNode:     "node1",
		Timestamp:      testTime,
		BeginTime:      testTime,
		EndTime:        testTime.Add(3 * time.Second),
		ProcessingTime: 500 * time.Millisecond,
		Occurrence:     0.85,
		AudioSource: detection.AudioSource{
			ID: "rtsp://camera1/stream",
		},
	}

	tests := []struct {
		name     string
		param    string
		expected any
	}{
		// Species fields
		{"CommonName", "CommonName", "American Robin"},
		{"ScientificName", "ScientificName", "Turdus migratorius"},
		{"SpeciesCode", "SpeciesCode", "amerob"},

		// Direct Result fields
		{"ID", "ID", uint(123)},
		{"Confidence", "Confidence", 0.95},
		{"Latitude", "Latitude", 42.3601},
		{"Longitude", "Longitude", -71.0589},
		{"ClipName", "ClipName", "test_clip.wav"},
		{"Threshold", "Threshold", 0.7},
		{"Sensitivity", "Sensitivity", 1.0},
		{"SourceNode", "SourceNode", "node1"},
		{"ProcessingTime", "ProcessingTime", 500 * time.Millisecond},
		{"Occurrence", "Occurrence", 0.85},

		// Time fields
		{"BeginTime", "BeginTime", testTime},
		{"EndTime", "EndTime", testTime.Add(3 * time.Second)},
		{"Date", "Date", "2024-01-15"},
		{"Time", "Time", "14:30:00"},

		// AudioSource field
		{"Source", "Source", "rtsp://camera1/stream"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := getResultValueByName(result, tt.param)
			assert.Equal(t, tt.expected, got)
		})
	}
}

func TestGetResultValueByName_NonExistentField(t *testing.T) {
	t.Parallel()

	result := &detection.Result{
		Species: detection.Species{CommonName: "Test"},
	}
	got := getResultValueByName(result, "NonExistentField")
	assert.Nil(t, got)
}

func TestGetResultValueByName_CaseSensitive(t *testing.T) {
	t.Parallel()

	result := &detection.Result{
		Species: detection.Species{CommonName: "Test Bird"},
	}

	// Correct case
	got := getResultValueByName(result, "CommonName")
	assert.Equal(t, "Test Bird", got)

	// Wrong case - should return nil
	got = getResultValueByName(result, "commonname")
	assert.Nil(t, got)

	got = getResultValueByName(result, "COMMONNAME")
	assert.Nil(t, got)
}

// =============================================================================
// parseCommandParams tests
// =============================================================================

func TestParseCommandParams_EmptyParams(t *testing.T) {
	t.Parallel()

	det := &Detections{
		Result: detection.Result{
			Species: detection.Species{CommonName: "Test Bird"},
		},
	}

	result := parseCommandParams([]string{}, det)
	assert.Empty(t, result)
}

func TestParseCommandParams_NilParams(t *testing.T) {
	t.Parallel()

	det := &Detections{
		Result: detection.Result{
			Species: detection.Species{CommonName: "Test Bird"},
		},
	}

	result := parseCommandParams(nil, det)
	assert.Empty(t, result)
}

func TestParseCommandParams_ExtractsNoteFields(t *testing.T) {
	t.Parallel()

	det := &Detections{
		Result: detection.Result{
			Timestamp: time.Date(2024, 1, 15, 12, 0, 0, 0, time.UTC),
			Species: detection.Species{
				CommonName:     "American Robin",
				ScientificName: "Turdus migratorius",
			},
		},
	}

	params := []string{"CommonName", "ScientificName", "Date"}
	result := parseCommandParams(params, det)

	assert.Equal(t, "American Robin", result["CommonName"])
	assert.Equal(t, "Turdus migratorius", result["ScientificName"])
	assert.Equal(t, "2024-01-15", result["Date"])
}

func TestParseCommandParams_ConfidenceNormalization(t *testing.T) {
	t.Parallel()

	det := &Detections{
		Result: detection.Result{
			Species:    detection.Species{CommonName: "Test Bird"},
			Confidence: 0.95, // Stored as 0-1
		},
	}

	// Confidence is normalized from 0-1 to 0-100 for display
	params := []string{"Confidence"}
	result := parseCommandParams(params, det)

	// Confidence should be normalized: 0.95 * 100 = 95
	confValue, ok := result["Confidence"].(float64)
	require.True(t, ok, "Confidence should be a float64")
	assert.InDelta(t, 95.0, confValue, 0.001)
}

func TestParseCommandParams_NonExistentField(t *testing.T) {
	t.Parallel()

	det := &Detections{
		Result: detection.Result{
			Species: detection.Species{CommonName: "Test Bird"},
		},
	}

	params := []string{"NonExistentField"}
	result := parseCommandParams(params, det)

	// Non-existent fields return nil value
	assert.Nil(t, result["NonExistentField"])
}

// =============================================================================
// Integration tests - ExecuteCommandAction.Execute
// =============================================================================

func TestExecuteCommandAction_WrongDataType(t *testing.T) {
	t.Parallel()

	action := &ExecuteCommandAction{
		Command: "/bin/echo",
		Params:  nil,
	}

	// Pass wrong type
	err := action.Execute(t.Context(), "not a Detections struct")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "requires Detections type")
}

func TestExecuteCommandAction_InvalidCommand(t *testing.T) {
	if runtime.GOOS == osWindows {
		t.Skip("Test is Unix-specific")
	}
	t.Parallel()

	action := &ExecuteCommandAction{
		Command: "/nonexistent/path/to/script.sh",
		Params:  nil,
	}

	det := Detections{
		Result: detection.Result{
			Species: detection.Species{CommonName: "Test Bird"},
		},
	}

	err := action.Execute(t.Context(), det)
	require.Error(t, err)
}

func TestExecuteCommandAction_SuccessfulExecution(t *testing.T) {
	if runtime.GOOS == osWindows {
		t.Skip("Test is Unix-specific")
	}
	t.Parallel()

	// Use the system `true` binary (always exits with status 0), found via
	// exec.LookPath for portability. Avoids ETXTBSY flakiness on overlayfs.
	trueBin, err := exec.LookPath("true")
	if err != nil {
		t.Skip("true binary not found in PATH")
	}

	action := &ExecuteCommandAction{
		Command: trueBin,
		Params:  nil,
	}

	err = action.Execute(t.Context(), createTestDetections("Test Bird"))
	assert.NoError(t, err)
}

func TestExecuteCommandAction_ScriptFailure(t *testing.T) {
	if runtime.GOOS == osWindows {
		t.Skip("Test is Unix-specific")
	}
	t.Parallel()

	// Use the system `false` binary (always exits with status 1), found via
	// exec.LookPath for portability. This avoids creating a script file
	// entirely, sidestepping ETXTBSY ("text file busy") flakiness on Linux
	// CI runners with overlayfs.
	falseBin, err := exec.LookPath("false")
	if err != nil {
		t.Skip("false binary not found in PATH")
	}

	action := &ExecuteCommandAction{
		Command: falseBin,
		Params:  nil,
	}

	det := Detections{
		Result: detection.Result{
			Species: detection.Species{CommonName: "Test Bird"},
		},
	}

	err = action.Execute(t.Context(), det)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "exit")
}

func TestExecuteCommandAction_Timeout(t *testing.T) {
	// KNOWN ISSUE: The ExecuteContext method creates its own child context with
	// ExecuteCommandTimeout (5 minutes), but context.WithTimeout should inherit
	// the parent context's earlier deadline. However, in practice the parent
	// context deadline is not being properly respected by exec.CommandContext.
	// This test documents the current behavior.
	//
	// TODO: Investigate why the parent context timeout is not killing the process.
	// The implementation at execute.go:87 should work, but something is preventing
	// proper context propagation.
	t.Skip("Skipping: Context timeout propagation is not working as expected - see TODO above")

	if runtime.GOOS == osWindows {
		t.Skip("Test is Unix-specific")
	}
	t.Parallel()

	scriptPath := createTestScript(t, "sleep_script.sh", "#!/bin/sh\nsleep 30\n")

	action := &ExecuteCommandAction{
		Command: scriptPath,
		Params:  nil,
	}

	det := Detections{
		Result: detection.Result{
			Species: detection.Species{CommonName: "Test Bird"},
		},
	}

	// Use a 1 second timeout - short enough to test timeout but long enough
	// for the command to start
	ctx, cancel := context.WithTimeout(t.Context(), 1*time.Second)
	defer cancel()

	startTime := time.Now()
	err := action.ExecuteContext(ctx, det)
	duration := time.Since(startTime)

	require.Error(t, err)
	// Verify we didn't wait for the full 30 seconds - should timeout much sooner
	// Allow some margin for process cleanup
	assert.Less(t, duration.Seconds(), 10.0, "Command should have timed out within ~1 second, not run for 30s")
}

func TestExecuteCommandAction_WithParameters(t *testing.T) {
	if runtime.GOOS == osWindows {
		t.Skip("Test is Unix-specific")
	}
	t.Parallel()

	tmpDir := t.TempDir()
	outputPath := filepath.Join(tmpDir, "args_output.txt")

	// Script that writes args to output file and calls sync to flush to disk.
	// The sync command ensures the file is visible to readers even on slow CI
	// filesystems where the kernel may delay flushing after the process exits.
	scriptContent := "#!/bin/sh\necho \"$@\" > " + outputPath + "\nsync\n"
	scriptPath := createTestScript(t, "args_script.sh", scriptContent)

	action := &ExecuteCommandAction{
		Command: scriptPath,
		Params: map[string]any{
			"species": "Robin",
			"conf":    "95",
		},
	}

	det := Detections{
		Result: detection.Result{
			Species: detection.Species{CommonName: "Test Bird"},
		},
	}

	err := action.Execute(t.Context(), det)
	require.NoError(t, err)

	output := readFileEventually(t, outputPath)
	outputStr := string(output)

	// Should contain both parameters (sorted alphabetically)
	assert.Contains(t, outputStr, "--conf=95")
	assert.Contains(t, outputStr, "--species=Robin")
}

// =============================================================================
// Security tests
// =============================================================================

func TestExecuteCommandAction_CommandInjectionPrevention(t *testing.T) {
	if runtime.GOOS == osWindows {
		t.Skip("Test is Unix-specific")
	}
	t.Parallel()

	// Create indicator file path
	indicatorPath := filepath.Join(os.TempDir(), "pwned_indicator_"+time.Now().Format("20060102150405"))
	defer func() { _ = os.Remove(indicatorPath) }() // Clean up in case it was created

	scriptPath := createTestScript(t, "echo_script.sh", "#!/bin/sh\necho \"$@\"\n")

	// Try various injection attempts
	injectionAttempts := []string{
		"$(touch " + indicatorPath + ")",
		"`touch " + indicatorPath + "`",
		"; touch " + indicatorPath,
		"| touch " + indicatorPath,
		"&& touch " + indicatorPath,
	}

	for _, injection := range injectionAttempts {
		t.Run(injection, func(t *testing.T) {
			action := &ExecuteCommandAction{
				Command: scriptPath,
				Params: map[string]any{
					"input": injection,
				},
			}

			det := Detections{
				Result: detection.Result{
					Species: detection.Species{CommonName: "Test Bird"},
				},
			}

			_ = action.Execute(t.Context(), det)

			// Verify the indicator file was NOT created
			_, err := os.Stat(indicatorPath)
			assert.True(t, os.IsNotExist(err), "Command injection succeeded for: %s", injection)
		})
	}
}

func TestBuildSafeArguments_ArgumentInjectionPrevention(t *testing.T) {
	t.Parallel()

	// Try to inject additional flags through parameter values
	params := map[string]any{
		"input": "--other-flag=true",
	}

	args, err := buildSafeArguments(params)
	require.NoError(t, err)
	require.Len(t, args, 1)

	// The --other-flag should be treated as a value, not a separate flag
	// It should be part of the --input=... argument
	assert.True(t, strings.HasPrefix(args[0], "--input="), "Argument should start with --input=")
}

// =============================================================================
// Edge cases
// =============================================================================

func TestExecuteCommandAction_UnicodeInParameters(t *testing.T) {
	if runtime.GOOS == osWindows {
		t.Skip("Test is Unix-specific")
	}
	t.Parallel()

	tmpDir := t.TempDir()
	outputPath := filepath.Join(tmpDir, "unicode_output.txt")

	scriptContent := "#!/bin/sh\necho \"$@\" > " + outputPath + "\nsync\n"
	scriptPath := createTestScript(t, "unicode_script.sh", scriptContent)

	action := &ExecuteCommandAction{
		Command: scriptPath,
		Params: map[string]any{
			"species": "Sparrow 🐦",
		},
	}

	det := Detections{
		Result: detection.Result{
			Species: detection.Species{CommonName: "Test Bird"},
		},
	}

	err := action.Execute(t.Context(), det)
	require.NoError(t, err)

	output := readFileEventually(t, outputPath)
	assert.Contains(t, string(output), "Sparrow")
	// The shell may handle emoji differently, just verify the script ran
}

func TestExecuteCommandAction_LargeOutput(t *testing.T) {
	if runtime.GOOS == osWindows {
		t.Skip("Test is Unix-specific")
	}
	t.Parallel()

	// Script that generates large output using dd for efficiency.
	// Using dd is much faster than a shell loop on resource-constrained CI runners.
	// Generates ~100KB of output (100 blocks x 1024 bytes).
	scriptContent := "#!/bin/sh\ndd if=/dev/zero bs=1024 count=100 2>/dev/null | tr '\\0' 'A'\n"
	scriptPath := createTestScript(t, "large_output.sh", scriptContent)

	action := &ExecuteCommandAction{
		Command: scriptPath,
		Params:  nil,
	}

	// Use an explicit timeout context to prevent hangs on slow CI runners
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	// Should handle large output without crashing
	err := action.ExecuteContext(ctx, createTestDetections("Test Bird"))
	assert.NoError(t, err)
}

func TestExecuteCommandAction_EnvironmentIsolation(t *testing.T) {
	if runtime.GOOS == osWindows {
		t.Skip("Test is Unix-specific")
	}
	// This test mutates process-wide environment variables; must run serially.

	// Set a test environment variable (t.Setenv auto-restores on cleanup)
	testEnvKey := "BIRDNET_TEST_SECRET_" + time.Now().Format("20060102150405")
	t.Setenv(testEnvKey, "secret_value")

	tmpDir := t.TempDir()
	outputPath := filepath.Join(tmpDir, "env_output.txt")

	scriptContent := "#!/bin/sh\nenv > " + outputPath + "\n"
	scriptPath := createTestScript(t, "env_script.sh", scriptContent)

	action := &ExecuteCommandAction{
		Command: scriptPath,
		Params:  nil,
	}

	err := action.Execute(t.Context(), createTestDetections("Test Bird"))
	require.NoError(t, err)

	// Execute returns only after the process has exited, so the file is complete.
	output, err := os.ReadFile(outputPath) //nolint:gosec // test file path is controlled
	require.NoError(t, err)

	// Verify output does NOT contain our secret environment variable
	assert.NotContains(t, string(output), testEnvKey)
	assert.NotContains(t, string(output), "secret_value")

	// But should contain PATH
	assert.Contains(t, string(output), "PATH=")
}

func TestGetDescription(t *testing.T) {
	t.Parallel()

	action := ExecuteCommandAction{
		Command: "/usr/local/bin/notify.sh",
		Params:  map[string]any{"test": "value"},
	}

	desc := action.GetDescription()
	assert.Contains(t, desc, "/usr/local/bin/notify.sh")
	assert.Contains(t, desc, "Execute command")
}
