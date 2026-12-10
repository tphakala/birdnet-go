package inference

import (
	"bufio"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tphakala/birdnet-go/internal/errors"
	ov "github.com/tphakala/birdnet-go/internal/inference/openvino"
	"github.com/tphakala/birdnet-go/internal/testutil"
)

// ovProbeHelperEnv marks a test-binary re-invocation as the probe child
// helper; its value selects the helper's behavior.
const ovProbeHelperEnv = "GO_OVPROBE_HELPER_MODE"

const (
	// ovProbeReadyEnv names the file a helper creates once it is ready to be killed.
	ovProbeReadyEnv = "GO_OVPROBE_HELPER_READY"
	// ovProbeHeldSuffix on a helper mode starts a descendant that inherits the
	// helper's stdin, stdout and stderr, then plays the mode before the suffix.
	ovProbeHeldSuffix = "-held"
	// ovProbeHolderLife bounds how long a helper waits to be released.
	ovProbeHolderLife = time.Minute
	// ovProbeHelperFailed is the exit code of a helper that could not set itself up.
	// No mode exits with it, so the test fails instead of passing without its setup.
	ovProbeHelperFailed = 4
	// ovProbeShortTimeout is the probe timeout of the runOVProbe tests that let it
	// expire. A timeout near zero would make the start of the child fail instead.
	ovProbeShortTimeout = 500 * time.Millisecond
	// ovProbeStderrFlood is how much the "stderr-flood" helper writes between its
	// first and its last stderr line.
	ovProbeStderrFlood = 16 << 20
	// ovProbeStderrFloodMaxHeap is how much the live heap may grow in that run, far
	// above what the bounded collector keeps and far below the flood.
	ovProbeStderrFloodMaxHeap = ovProbeStderrFlood / 4
	ovProbeStderrFirstLine    = "first stderr line"
	ovProbeStderrLastLine     = "last stderr line"
)

// The helper modes, the values of ovProbeHelperEnv.
const (
	ovProbeModeOK           = "ok"
	ovProbeModeMultiGPU     = "multi-gpu"
	ovProbeModeMultiGPUInfo = "multi-gpu-info"
	ovProbeModeCrash        = "crash"
	ovProbeModeCrashAfterOK = "crash-after-ok"
	ovProbeModeOKOnRelease  = "ok-on-release"
	ovProbeModeLongLine     = "long-line"
	ovProbeModeStderrFlood  = "stderr-flood"
	ovProbeModeNoMarker     = "no-marker"
	ovProbeModeOKThenHang   = "ok-then-hang"
	ovProbeModeHang         = "hang"
	// ovProbeModeHold is the mode of the descendant a "-held" helper starts.
	ovProbeModeHold = "hold"
)

// TestOVProbeHelperProcess is not a real test: it is the body of the fake
// probe child. The probe tests re-invoke the test binary with
// ovProbeHelperEnv set, and this "test" then plays the requested child role.
func TestOVProbeHelperProcess(t *testing.T) {
	mode := os.Getenv(ovProbeHelperEnv)
	if mode == "" {
		t.Skip("not a helper invocation")
	}
	if base, held := strings.CutSuffix(mode, ovProbeHeldSuffix); held {
		startOVProbePipeHolder()
		mode = base
	}
	switch mode {
	case ovProbeModeHold:
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	case ovProbeModeOK:
		fmt.Println("INFO some interleaved log line")
		fmt.Println("OVPROBE_DEVICE=CPU")
		fmt.Println("OVPROBE_DEVICE=GPU")
		fmt.Println("OVPROBE_OK")
		os.Exit(0)
	case ovProbeModeMultiGPU:
		// A host with an iGPU and a discrete card: OpenVINO lists only the
		// indexed GPU names and no bare "GPU".
		fmt.Println("OVPROBE_DEVICE=CPU")
		fmt.Println("OVPROBE_DEVICE=GPU.0")
		fmt.Println("OVPROBE_DEVICE=GPU.1")
		fmt.Println("OVPROBE_OK")
		os.Exit(0)
	case ovProbeModeMultiGPUInfo:
		// The same host as "multi-gpu", from a child that also reports the
		// DEVICE_TYPE and FULL_DEVICE_NAME of every device.
		fmt.Println("OVPROBE_DEVICE=CPU")
		fmt.Println("OVPROBE_DEVICE=GPU.0")
		fmt.Println("OVPROBE_DEVICE=GPU.1")
		fmt.Println("OVPROBE_DEVICE_INFO=CPU|integrated|Test CPU")
		fmt.Println("OVPROBE_DEVICE_INFO=GPU.0|integrated|Test iGPU (iGPU)")
		fmt.Println("OVPROBE_DEVICE_INFO=GPU.1|discrete|Test Arc A750 (dGPU)")
		fmt.Println("OVPROBE_OK")
		os.Exit(0)
	case ovProbeModeCrash:
		// Stands in for the driver-stack abort: marker lines already written,
		// then the child dies without the completion marker.
		fmt.Println("OVPROBE_DEVICE=CPU")
		fmt.Fprintln(os.Stderr, "free(): invalid next size (fast)")
		os.Exit(2)
	case ovProbeModeCrashAfterOK:
		// The answer is complete, but the driver stack faults while shutting down.
		fmt.Println("OVPROBE_DEVICE=CPU")
		fmt.Println("OVPROBE_OK")
		fmt.Fprintln(os.Stderr, "free(): invalid next size (fast)")
		os.Exit(2)
	case ovProbeModeOKOnRelease:
		_, _ = io.Copy(io.Discard, os.Stdin)
		fmt.Println("OVPROBE_DEVICE=CPU")
		fmt.Println("OVPROBE_OK")
		os.Exit(0)
	case ovProbeModeLongLine:
		// Far more than the scanner and a pipe hold, so the child only finishes
		// when the parent reads past the line.
		fmt.Println(strings.Repeat("x", 4*ovProbeMaxLineBytes))
		fmt.Println("OVPROBE_OK")
		os.Exit(0)
	case ovProbeModeStderrFlood:
		fmt.Fprintln(os.Stderr, ovProbeStderrFirstLine)
		fmt.Fprintln(os.Stderr, strings.Repeat("x", ovProbeStderrFlood))
		fmt.Fprintln(os.Stderr, ovProbeStderrLastLine)
		os.Exit(2)
	case ovProbeModeNoMarker:
		// Exits cleanly but never prints the completion marker (e.g. killed
		// stdout, or an unexpected code path).
		fmt.Println("something unrelated")
		os.Exit(0)
	case ovProbeModeOKThenHang:
		// The answer is complete, but the driver stack hangs while shutting down.
		fmt.Println("OVPROBE_DEVICE=CPU")
		fmt.Println("OVPROBE_OK")
		signalOVProbeReady()
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	case ovProbeModeHang:
		time.Sleep(2 * ovProbeHolderLife) // a child that is never killed outlasts every bound
		os.Exit(0)
	default:
		fmt.Fprintf(os.Stderr, "unknown helper mode %q\n", mode)
		os.Exit(3)
	}
}

// startOVProbePipeHolder runs in the fake child. It starts the descendant that
// keeps the child's pipes open and announces it through ovProbeReadyEnv.
func startOVProbePipeHolder() {
	holder := exec.Command(os.Args[0], os.Args[1:]...)
	holder.Env = append(os.Environ(), ovProbeHelperEnv+"="+ovProbeModeHold)
	holder.Stdin, holder.Stdout, holder.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := holder.Start(); err != nil {
		os.Exit(ovProbeHelperFailed)
	}
	signalOVProbeReady()
}

// signalOVProbeReady runs in the fake child and creates the ovProbeReadyEnv file.
func signalOVProbeReady() {
	if err := os.WriteFile(os.Getenv(ovProbeReadyEnv), nil, 0o600); err != nil {
		os.Exit(ovProbeHelperFailed)
	}
}

// fakeOVProbeChild points the probe's command seam at this test binary running
// TestOVProbeHelperProcess in the given mode, and returns a call counter. The
// counter is guarded because concurrent callers may launch children.
func fakeOVProbeChild(t *testing.T, mode string) *ovProbeCallCounter {
	t.Helper()
	calls := &ovProbeCallCounter{}
	origNew := ovProbeNewCommand
	origExe := ovProbeExecutable
	ovProbeExecutable = os.Executable
	ovProbeNewCommand = func(ctx context.Context, exe, _ string) *exec.Cmd {
		calls.inc()
		cmd := exec.CommandContext(ctx, exe, "-test.run=TestOVProbeHelperProcess", "-test.v=false")
		// Under -race a process exiting 0 otherwise sleeps for a second first.
		cmd.Env = append(os.Environ(), ovProbeHelperEnv+"="+mode, "GORACE=atexit_sleep_ms=0")
		return cmd
	}
	t.Cleanup(func() {
		ovProbeNewCommand = origNew
		ovProbeExecutable = origExe
		resetOVProbeForTest()
	})
	resetOVProbeForTest()
	return calls
}

// releasableOVProbeChild is fakeOVProbeChild with a stdin that stays open until
// release is called, the test ends or ovProbeHolderLife passes. A child or a
// descendant reading stdin to EOF ends then, so none outlives the test. cancel
// replaces the kill when the probe deadline passes.
func releasableOVProbeChild(t *testing.T, mode string, cancel func(cmd *exec.Cmd, release func()) error) {
	t.Helper()
	fakeOVProbeChild(t, mode)
	r, w, err := os.Pipe()
	require.NoError(t, err)
	release := func() { _ = w.Close() }
	timer := time.AfterFunc(ovProbeHolderLife, release)
	t.Cleanup(func() {
		timer.Stop()
		release()
		_ = r.Close()
	})
	newCommand := ovProbeNewCommand
	ovProbeNewCommand = func(ctx context.Context, exe, libraryPath string) *exec.Cmd {
		cmd := newCommand(ctx, exe, libraryPath)
		cmd.Stdin = r
		cmd.Cancel = func() error { return cancel(cmd, release) }
		return cmd
	}
}

// killableOVProbeChild is releasableOVProbeChild with the real kill, held back
// until the child has signaled that it is ready. A child that does not within
// ovProbeHolderLife fails the test.
func killableOVProbeChild(t *testing.T, mode string) {
	t.Helper()
	ready := filepath.Join(t.TempDir(), "ready")
	t.Setenv(ovProbeReadyEnv, ready)
	// A run killed or failed before that passes for a plain hang.
	t.Cleanup(func() { assert.FileExists(t, ready, "the child never became ready") })
	releasableOVProbeChild(t, mode, func(cmd *exec.Cmd, _ func()) error {
		for giveUp := time.Now().Add(ovProbeHolderLife); time.Now().Before(giveUp); time.Sleep(time.Millisecond) {
			if _, err := os.Stat(ready); err == nil {
				break
			}
		}
		return cmd.Process.Kill()
	})
}

// ovProbeCallCounter counts fake child launches across goroutines.
type ovProbeCallCounter struct {
	mu sync.Mutex
	n  int
}

func (c *ovProbeCallCounter) inc() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
}

func (c *ovProbeCallCounter) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// resetOVProbeForTest clears the per-process probe state between tests.
func resetOVProbeForTest() {
	ovProbe.mu.Lock()
	defer ovProbe.mu.Unlock()
	ovProbe.results = map[string]ovProbeResult{}
	ovProbe.inFlight = map[string]chan struct{}{}
	ovProbe.timedOut = map[string]ovProbeTimedOut{}
	ovProbe.lastPath = ""
}

// shortenOVProbeTimeout lowers the probe timeout for the test's lifetime.
func shortenOVProbeTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	orig := ovProbeTimeout
	ovProbeTimeout = d
	t.Cleanup(func() { ovProbeTimeout = orig })
}

// setOVProbeWaitDelay sets the pipe wait delay for the test's lifetime.
func setOVProbeWaitDelay(t *testing.T, d time.Duration) {
	t.Helper()
	orig := ovProbeWaitDelay
	ovProbeWaitDelay = d
	t.Cleanup(func() { ovProbeWaitDelay = orig })
}

// TestNewOVProbeCommandArgs pins the probe child invocation. The openvino-tagged
// classifier test binary serves this exact argv itself (serveOVProbeChildIfRequested
// in internal/classifier/openvino_probe_child_test.go), so a change here must be
// made there as well; TestOpenVINOProbeChildHook_ServesProbe in that package fails
// when the two drift apart.
func TestNewOVProbeCommandArgs(t *testing.T) {
	t.Parallel()

	const (
		exe         = "/path/to/binary"
		libraryPath = "/opt/openvino/lib/libopenvino_c.so"
	)
	cmd := newOVProbeCommand(t.Context(), exe, libraryPath)
	assert.Equal(t, []string{exe, "support", "openvino-probe", "--library-path", libraryPath}, cmd.Args)
}

func TestParseOVProbeOutput(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		input       string
		wantDevices []string
		wantInfo    []OpenVINODevice
		wantOK      bool
	}{
		{
			name:        "devices with interleaved logging",
			input:       "INFO starting up\nOVPROBE_DEVICE=CPU\nnoise\nOVPROBE_DEVICE=GPU\nOVPROBE_OK\n",
			wantDevices: []string{"CPU", "GPU"},
			wantInfo:    []OpenVINODevice{{Name: "CPU"}, {Name: "GPU"}},
			wantOK:      true,
		},
		{
			name:        "no devices but completed",
			input:       "OVPROBE_OK\n",
			wantDevices: nil,
			wantInfo:    nil,
			wantOK:      true,
		},
		{
			name:        "truncated output without completion marker",
			input:       "OVPROBE_DEVICE=CPU\n",
			wantDevices: []string{"CPU"},
			wantInfo:    []OpenVINODevice{{Name: "CPU"}},
			wantOK:      false,
		},
		{
			name:        "empty device name ignored",
			input:       "OVPROBE_DEVICE=\nOVPROBE_OK\n",
			wantDevices: nil,
			wantInfo:    nil,
			wantOK:      true,
		},
		{
			name:        "info lines attach to the device of the same name",
			input:       "OVPROBE_DEVICE=CPU\nOVPROBE_DEVICE=GPU.1\nOVPROBE_DEVICE_INFO=GPU.1|discrete|Arc\nOVPROBE_OK\n",
			wantDevices: []string{"CPU", "GPU.1"},
			wantInfo:    []OpenVINODevice{{Name: "CPU"}, {Name: "GPU.1", Type: "discrete", FullName: "Arc"}},
			wantOK:      true,
		},
		{
			name:        "info line for an unlisted device is ignored",
			input:       "OVPROBE_DEVICE=CPU\nOVPROBE_DEVICE_INFO=GPU.7|discrete|Ghost\nOVPROBE_OK\n",
			wantDevices: []string{"CPU"},
			wantInfo:    []OpenVINODevice{{Name: "CPU"}},
			wantOK:      true,
		},
		{
			name:        "malformed info lines are ignored",
			input:       "OVPROBE_DEVICE=GPU\nOVPROBE_DEVICE_INFO=GPU|discrete\nOVPROBE_DEVICE_INFO=\nOVPROBE_OK\n",
			wantDevices: []string{"GPU"},
			wantInfo:    []OpenVINODevice{{Name: "GPU"}},
			wantOK:      true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			devices, info, sawOK, err := parseOVProbeOutput(strings.NewReader(tt.input))
			require.NoError(t, err)
			assert.Equal(t, tt.wantDevices, devices)
			assert.Equal(t, tt.wantInfo, info)
			assert.Equal(t, tt.wantOK, sawOK)
		})
	}
}

// TestOVProbeOutputRoundTrip pins that what the child writes is what the parent
// reads back: a full name with spaces, parentheses and the field separator, and
// values carrying CR or LF (which would otherwise split the line).
func TestOVProbeOutputRoundTrip(t *testing.T) {
	t.Parallel()
	devices := []OpenVINODevice{
		{Name: "CPU", Type: "integrated", FullName: "12th Gen Intel(R) Core(TM) i7-1260P"},
		{Name: "GPU.0", Type: "integrated", FullName: "Intel(R) UHD Graphics 730 (iGPU)"},
		{Name: "GPU.1", Type: "discrete", FullName: "Vendor | Model (dGPU)"},
		{Name: "GPU.2", Type: "dis\ncrete\r", FullName: "two\r\nlines"},
		{Name: "NPU"},
	}

	var buf strings.Builder
	require.NoError(t, writeOVProbeOutput(&buf, devices))
	names, info, sawOK, err := parseOVProbeOutput(strings.NewReader(buf.String()))
	require.NoError(t, err)

	assert.True(t, sawOK)
	assert.Equal(t, []string{"CPU", "GPU.0", "GPU.1", "GPU.2", "NPU"}, names)
	assert.Equal(t, []OpenVINODevice{
		devices[0], devices[1], devices[2],
		{Name: "GPU.2", Type: "dis crete", FullName: "two lines"},
		{Name: "NPU"},
	}, info)
}

func TestParseOVProbeOutputSurfacesReadErrors(t *testing.T) {
	t.Parallel()
	// A single line longer than the scanner's maximum must be reported, not
	// silently mistaken for a probe that never printed its completion marker.
	huge := strings.Repeat("x", ovProbeMaxLineBytes+1) + "\nOVPROBE_OK\n"
	_, _, sawOK, err := parseOVProbeOutput(strings.NewReader(huge))
	require.Error(t, err)
	assert.False(t, sawOK)
}

func TestRunOVProbeSuccess(t *testing.T) {
	fakeOVProbeChild(t, ovProbeModeOK)
	devices, _, cacheable, err := runOVProbe("libopenvino_c.so")
	require.NoError(t, err)
	assert.False(t, cacheable)
	assert.Equal(t, []string{"CPU", "GPU"}, devices)
}

func TestRunOVProbeChildCrashIsCacheable(t *testing.T) {
	for _, mode := range []string{ovProbeModeCrash, ovProbeModeCrashAfterOK} {
		t.Run(mode, func(t *testing.T) {
			fakeOVProbeChild(t, mode)
			_, _, cacheable, err := runOVProbe("libopenvino_c.so")
			require.Error(t, err)
			assert.True(t, cacheable, "a child verdict must be remembered")
			assert.Contains(t, err.Error(), "child failed")
			assert.Contains(t, err.Error(), "invalid next size")
		})
	}
}

func TestRunOVProbeMissingCompletionMarkerIsCacheable(t *testing.T) {
	fakeOVProbeChild(t, ovProbeModeNoMarker)
	_, _, cacheable, err := runOVProbe("libopenvino_c.so")
	require.Error(t, err)
	assert.True(t, cacheable)
	assert.Contains(t, err.Error(), "completion marker")
}

func TestRunOVProbeTimeoutIsTransient(t *testing.T) {
	for mode, fake := range map[string]func(*testing.T, string){
		ovProbeModeHang:       func(t *testing.T, mode string) { t.Helper(); fakeOVProbeChild(t, mode) },
		ovProbeModeOKThenHang: killableOVProbeChild,
	} {
		t.Run(mode, func(t *testing.T) {
			fake(t, mode)
			shortenOVProbeTimeout(t, ovProbeShortTimeout)
			_, _, cacheable, err := runOVProbe("libopenvino_c.so")
			require.Error(t, err)
			require.ErrorIs(t, err, errOVProbeTimedOut, "the sentinel is what starts the cooldown")
			assert.False(t, cacheable, "a timeout is not a child verdict and must not be cached")
			assert.Contains(t, err.Error(), "timed out")
		})
	}
}

// TestRunOVProbeDescendantHoldsPipes pins that a process the child left behind,
// which keeps stdout and stderr open, delays the result by the wait delay only,
// and that it does not turn the result into something else.
func TestRunOVProbeDescendantHoldsPipes(t *testing.T) {
	const waitDelay = 500 * time.Millisecond
	tests := []struct {
		mode        string
		timeout     time.Duration
		wantDevices []string
		wantInfo    []OpenVINODevice
		wantTimeout bool
	}{
		{
			mode:        ovProbeModeOK,
			timeout:     time.Minute,
			wantDevices: []string{"CPU", "GPU"},
			wantInfo:    []OpenVINODevice{{Name: "CPU"}, {Name: "GPU"}},
		},
		{mode: ovProbeModeNoMarker, timeout: time.Minute},
		{mode: ovProbeModeHang, timeout: ovProbeShortTimeout, wantTimeout: true},
	}
	for _, tt := range tests {
		t.Run(tt.mode, func(t *testing.T) {
			testutil.VerifyNoLeaks(t)
			killableOVProbeChild(t, tt.mode+ovProbeHeldSuffix)
			shortenOVProbeTimeout(t, tt.timeout)
			setOVProbeWaitDelay(t, waitDelay)
			minElapsed := waitDelay
			if tt.wantTimeout {
				minElapsed += tt.timeout
			}

			start := time.Now()
			devices, info, cacheable, err := runOVProbe("libopenvino_c.so")
			elapsed := time.Since(start)

			assert.GreaterOrEqual(t, elapsed, minElapsed, "the pipes must have been held")
			assert.Less(t, elapsed, ovProbeHolderLife, "the call must not wait for the holder")
			assert.False(t, cacheable)
			assert.Equal(t, tt.wantDevices, devices)
			assert.Equal(t, tt.wantInfo, info)
			switch {
			case tt.wantDevices != nil:
				require.NoError(t, err)
			case tt.wantTimeout:
				require.ErrorIs(t, err, errOVProbeTimedOut)
			default:
				require.ErrorContains(t, err, "reading child output")
				require.NotErrorIs(t, err, errOVProbeTimedOut)
			}
		})
	}
}

// TestRunOVProbeAcceptsCompleteAnswerAfterDeadline pins that a child which
// finished with a complete answer is believed although the deadline passed before
// it was reaped. Cancel lets the child finish and reports success, as a kill of a
// finished, unreaped child does.
func TestRunOVProbeAcceptsCompleteAnswerAfterDeadline(t *testing.T) {
	releasableOVProbeChild(t, ovProbeModeOKOnRelease, func(_ *exec.Cmd, release func()) error {
		release()
		return nil
	})
	shortenOVProbeTimeout(t, ovProbeShortTimeout)
	setOVProbeWaitDelay(t, ovProbeHolderLife)
	devices, _, cacheable, err := runOVProbe("libopenvino_c.so")
	require.NoError(t, err)
	assert.False(t, cacheable)
	assert.Equal(t, []string{"CPU"}, devices)
}

// TestRunOVProbeOverlongLineIsReadError pins that the rest of stdout is read after
// a line the scanner rejects, so the child can finish, and that the run is then a
// read error and not a verdict about the child.
func TestRunOVProbeOverlongLineIsReadError(t *testing.T) {
	fakeOVProbeChild(t, ovProbeModeLongLine)
	_, _, cacheable, err := runOVProbe("libopenvino_c.so")
	require.ErrorContains(t, err, bufio.ErrTooLong.Error())
	require.NotErrorIs(t, err, errOVProbeTimedOut)
	assert.False(t, cacheable)
}

// TestRunOVProbeStderrFloodIsBounded pins that a child flooding stderr cannot grow
// the parent. The command keeps its stderr collector reachable, so the live heap
// after the run includes whatever the collector still holds.
func TestRunOVProbeStderrFloodIsBounded(t *testing.T) {
	fakeOVProbeChild(t, ovProbeModeStderrFlood)
	newCommand := ovProbeNewCommand
	var cmd *exec.Cmd
	ovProbeNewCommand = func(ctx context.Context, exe, libraryPath string) *exec.Cmd {
		cmd = newCommand(ctx, exe, libraryPath)
		return cmd
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	_, _, _, err := runOVProbe("libopenvino_c.so")
	runtime.GC()
	runtime.ReadMemStats(&after)
	runtime.KeepAlive(cmd)
	require.ErrorContains(t, err, ovProbeStderrFirstLine)
	require.ErrorContains(t, err, ovProbeStderrLastLine)
	assert.Less(t, after.HeapAlloc, before.HeapAlloc+ovProbeStderrFloodMaxHeap)
}

func TestOVProbeStderrKeepsHeadAndTail(t *testing.T) {
	t.Parallel()
	const (
		between    = ovProbeStderrKeep + ovProbeStderrKeep/2 // all of it fits in both ends
		above      = 5*ovProbeStderrKeep + 1
		smallChunk = 7 // splits the cap unevenly
	)
	for _, size := range []int{between, above} {
		in := make([]byte, size)
		for i := range in {
			in[i] = byte('a' + i%23)
		}
		want := string(in)
		if size > 2*ovProbeStderrKeep {
			want = string(in[:ovProbeStderrKeep]) + string(in[size-ovProbeStderrKeep:])
		}
		for _, chunk := range []int{smallChunk, size} {
			t.Run(fmt.Sprintf("%d bytes in chunks of %d", size, chunk), func(t *testing.T) {
				t.Parallel()
				var w ovProbeStderr
				for part := range slices.Chunk(in, chunk) {
					n, err := w.Write(part)
					require.NoError(t, err)
					require.Equal(t, len(part), n, "a short write closes the pipe on the child")
				}
				assert.Equal(t, want, w.String())
			})
		}
	}
}

// TestOpenVINOHasDeviceMatchesGPUByClass pins that a multi-GPU host, which lists
// only GPU.0 and GPU.1, still reports a GPU: the capability gate must not look for
// the literal "GPU".
func TestOpenVINOHasDeviceMatchesGPUByClass(t *testing.T) {
	fakeOVProbeChild(t, ovProbeModeMultiGPU)
	if !ov.Supported {
		t.Skip("probe needs the openvino build tag")
	}

	_, err := OpenVINOProbeDevices("libopenvino_c.so")
	require.NoError(t, err)

	assert.True(t, OpenVINOHasDevice(OVDeviceGPU), "indexed GPUs satisfy a GPU request")
	assert.True(t, OpenVINOHasDevice("GPU.1"), "a concrete name still matches exactly")
	assert.False(t, OpenVINOHasDevice("GPU.2"))
}

// TestOpenVINOGPUs pins the status reader's contract: before any probe it
// answers nil and launches no child; after a probe it lists the GPU-class
// devices with the name and type the child reported, and no CPU entry.
func TestOpenVINOGPUs(t *testing.T) {
	calls := fakeOVProbeChild(t, ovProbeModeMultiGPUInfo)
	if !ov.Supported {
		t.Skip("probe needs the openvino build tag")
	}

	assert.Nil(t, OpenVINOGPUs(), "no probe has run yet")
	assert.Equal(t, 0, calls.count(), "the status reader must never launch a child")

	all, err := OpenVINOProbeDeviceInfo("libopenvino_c.so")
	require.NoError(t, err)
	assert.Len(t, all, 3, "the full probe result keeps the CPU entry")

	assert.Equal(t, []OpenVINODevice{
		{Name: "GPU.0", Type: "integrated", FullName: "Test iGPU (iGPU)"},
		{Name: "GPU.1", Type: "discrete", FullName: "Test Arc A750 (dGPU)"},
	}, OpenVINOGPUs())
	assert.Equal(t, 1, calls.count())
}

// TestOpenVINOGPUsFromOldChild pins that a child without info lines (a binary
// replaced under a running service) still yields the GPUs, with the name and
// type left empty.
func TestOpenVINOGPUsFromOldChild(t *testing.T) {
	fakeOVProbeChild(t, ovProbeModeMultiGPU)
	if !ov.Supported {
		t.Skip("probe needs the openvino build tag")
	}

	_, err := OpenVINOProbeDevices("libopenvino_c.so")
	require.NoError(t, err)

	assert.Equal(t, []OpenVINODevice{{Name: "GPU.0"}, {Name: "GPU.1"}}, OpenVINOGPUs())
}

func TestOpenVINOProbeDevicesCachesResult(t *testing.T) {
	calls := fakeOVProbeChild(t, ovProbeModeOK)

	first, err1 := OpenVINOProbeDevices("libopenvino_c.so")
	second, err2 := OpenVINOProbeDevices("libopenvino_c.so")

	if !ov.Supported {
		// Without the openvino build tag the probe short-circuits before any
		// child runs; the seam proves that.
		require.Error(t, err1)
		require.Error(t, err2)
		assert.Equal(t, 0, calls.count())
		return
	}
	require.NoError(t, err1)
	require.NoError(t, err2)
	assert.Equal(t, first, second)
	assert.Equal(t, 1, calls.count(), "second call must be served from the cache")

	// A cached result also answers OpenVINOHasDevice without new children.
	assert.True(t, OpenVINOHasDevice("GPU"))
	assert.False(t, OpenVINOHasDevice("NPU"))
	assert.Equal(t, 1, calls.count())
}

func TestOpenVINOProbeDevicesCachesChildFailure(t *testing.T) {
	calls := fakeOVProbeChild(t, ovProbeModeCrash)

	_, err1 := OpenVINOProbeDevices("libopenvino_c.so")
	_, err2 := OpenVINOProbeDevices("libopenvino_c.so")

	require.Error(t, err1)
	require.Error(t, err2)
	if !ov.Supported {
		assert.Equal(t, 0, calls.count())
		return
	}
	assert.Equal(t, 1, calls.count(), "a crashing probe child must not be re-executed")
	// A cached failure gates OpenVINOHasDevice closed.
	assert.False(t, OpenVINOHasDevice("GPU"))
}

func TestOpenVINOProbeDevicesRemembersTimeoutWithoutCaching(t *testing.T) {
	calls := fakeOVProbeChild(t, ovProbeModeHang)
	shortenOVProbeTimeout(t, 300*time.Millisecond)

	_, err1 := OpenVINOProbeDevices("libopenvino_c.so")
	_, err2 := OpenVINOProbeDevices("libopenvino_c.so")

	require.Error(t, err1)
	require.Error(t, err2)
	if !ov.Supported {
		assert.Equal(t, 0, calls.count())
		return
	}
	assert.Equal(t, 1, calls.count(), "the next call in the cooldown must not launch a child")
	assert.Same(t, err1, err2)
	// Nothing cached, so readers see the pre-probe state rather than a verdict.
	_, status, _ := cachedOVProbeDevices()
	assert.Equal(t, ovProbeNotRun, status)
	assert.Equal(t, OVProbeStatusNotRun, OpenVINORuntimeSnapshot().ProbeStatus)
}

// ovProbeOutcome is what a scripted probe run reports.
type ovProbeOutcome int

const (
	ovOutcomeOK ovProbeOutcome = iota
	ovOutcomeTimeout
	ovOutcomeStartError
	ovOutcomeChildFailure
)

// scriptOVProbeRun replaces the probe run with a fake that reports *outcome,
// and returns a launch counter. A timeout sleeps for ovProbeTimeout, so call it
// inside a synctest bubble; a real child cannot run there, because a pipe read
// keeps the fake clock from advancing. Every error is newly built.
func scriptOVProbeRun(t *testing.T, outcome *ovProbeOutcome) *ovProbeCallCounter {
	t.Helper()
	calls := &ovProbeCallCounter{}
	orig := ovProbeRun
	ovProbeRun = func(string) (devices []string, info []OpenVINODevice, cacheable bool, err error) {
		calls.inc()
		switch *outcome {
		case ovOutcomeTimeout:
			time.Sleep(ovProbeTimeout)
			return nil, nil, false, errors.Newf("probe: %w", errOVProbeTimedOut).Build()
		case ovOutcomeStartError:
			return nil, nil, false, errors.Newf("probe: start failed").Build()
		case ovOutcomeChildFailure:
			return nil, nil, true, errors.Newf("probe: child failed").Build()
		default:
			return []string{"CPU", "GPU"}, []OpenVINODevice{{Name: "CPU"}, {Name: "GPU"}}, false, nil
		}
	}
	t.Cleanup(func() {
		ovProbeRun = orig
		resetOVProbeForTest()
	})
	resetOVProbeForTest()
	return calls
}

// TestOVProbeTimeoutCooldown pins which calls launch a child after a timeout,
// which error the others get, and that cache readers never see a timeout as a
// verdict.
func TestOVProbeTimeoutCooldown(t *testing.T) {
	const pathA, pathB = "/a/libopenvino_c.so", "/b/libopenvino_c.so"
	type step struct {
		wait    time.Duration
		path    string
		outcome ovProbeOutcome // what a child launched by this step would report
		from    int            // the step whose child answers this call; its own index means it launches one
		status  ovProbeCacheStatus
	}
	tests := []struct {
		name  string
		steps []step
	}{
		{"window", []step{
			{0, pathA, ovOutcomeTimeout, 0, ovProbeNotRun},
			{0, pathA, ovOutcomeOK, 0, ovProbeNotRun},
			{ovProbeTimeoutCooldown - 1, pathA, ovOutcomeOK, 0, ovProbeNotRun},
			{1, pathA, ovOutcomeTimeout, 3, ovProbeNotRun},
			{ovProbeTimeoutCooldown - 1, pathA, ovOutcomeOK, 3, ovProbeNotRun},
			{1, pathA, ovOutcomeOK, 5, ovProbeCached},
			{0, pathA, ovOutcomeTimeout, 5, ovProbeCached},
		}},
		{"paths", []step{
			{0, pathA, ovOutcomeTimeout, 0, ovProbeNotRun},
			{0, pathB, ovOutcomeTimeout, 1, ovProbeNotRun},
			{0, pathA, ovOutcomeOK, 0, ovProbeNotRun},
			{0, pathB, ovOutcomeOK, 1, ovProbeNotRun},
		}},
		{"other failures of the retry", []step{
			{0, pathA, ovOutcomeTimeout, 0, ovProbeNotRun},
			{ovProbeTimeoutCooldown, pathA, ovOutcomeStartError, 1, ovProbeNotRun},
			{0, pathA, ovOutcomeChildFailure, 2, ovProbeCached},
			{ovProbeTimeoutCooldown, pathA, ovOutcomeOK, 2, ovProbeCached},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var outcome ovProbeOutcome
				calls := scriptOVProbeRun(t, &outcome)
				errs := make([]error, 0, len(tt.steps))
				for i, s := range tt.steps {
					time.Sleep(s.wait)
					outcome = s.outcome
					before, begin := calls.count(), time.Now()
					_, err := sharedOVProbe(s.path)
					launches := s.from == i
					assert.Equalf(t, launches, calls.count() > before, "step %d launch", i)
					if !launches {
						assert.Zerof(t, time.Since(begin), "step %d waited", i)
					}
					if tt.steps[s.from].outcome == ovOutcomeOK {
						require.NoErrorf(t, err, "step %d", i)
					} else {
						require.Errorf(t, err, "step %d", i)
						// The very error of the child that answers, and of no other.
						for j, earlier := range errs {
							if tt.steps[j].from == s.from {
								assert.Samef(t, earlier, err, "step %d, error of step %d", i, j)
							} else {
								assert.NotSamef(t, earlier, err, "step %d, error of step %d", i, j)
							}
						}
					}
					errs = append(errs, err)
					_, status, _ := cachedOVProbeDevices()
					assert.Equalf(t, s.status, status, "step %d cache status", i)
				}
			})
		})
	}
}

// TestOVProbeTimeoutReleasesWaiters pins that callers waiting on a probe that
// times out all get its error, in the first window and after a retry, rather
// than each starting the next child.
func TestOVProbeTimeoutReleasesWaiters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		outcome := ovOutcomeTimeout
		calls := scriptOVProbeRun(t, &outcome)
		for round := 1; round <= 2; round++ {
			const callers = 4
			errs := make([]error, callers)
			begin := time.Now()
			var wg sync.WaitGroup
			for i := range callers {
				wg.Go(func() { _, errs[i] = sharedOVProbe("/a/libopenvino_c.so") })
			}
			wg.Wait()
			assert.Equal(t, ovProbeTimeout, time.Since(begin), "round %d", round)
			assert.Equal(t, round, calls.count())
			require.ErrorIs(t, errs[0], errOVProbeTimedOut)
			for _, err := range errs {
				assert.Same(t, errs[0], err)
			}
			time.Sleep(ovProbeTimeoutCooldown)
		}
	})
}

func TestOpenVINOProbeDevicesCachesPerLibraryPath(t *testing.T) {
	calls := fakeOVProbeChild(t, ovProbeModeOK)

	_, errA := OpenVINOProbeDevices("libopenvino_c.so")
	_, errB := OpenVINOProbeDevices("/opt/custom/libopenvino_c.so")
	_, errA2 := OpenVINOProbeDevices("libopenvino_c.so")

	if !ov.Supported {
		require.Error(t, errA)
		require.Error(t, errB)
		require.Error(t, errA2)
		return
	}
	require.NoError(t, errA)
	require.NoError(t, errB)
	require.NoError(t, errA2)
	assert.Equal(t, 2, calls.count(), "A -> B -> A must probe each path once")
	assert.Equal(t, OVProbeStatusCached, OpenVINORuntimeSnapshot().ProbeStatus)
}

func TestOpenVINOHasDeviceDoesNotBlockOnInFlightProbe(t *testing.T) {
	if !ov.Supported {
		t.Skip("probe short-circuits without the openvino build tag")
	}
	// If an assertion below fails before <-done, the probe goroutine (and its
	// child) would outlive the test; make that a reported leak, not a silent one.
	testutil.VerifyNoLeaks(t)

	calls := fakeOVProbeChild(t, ovProbeModeHang)
	shortenOVProbeTimeout(t, 2*time.Second)

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = OpenVINOProbeDevices("libopenvino_c.so")
	}()
	// Wait for the goroutine to register its in-flight probe.
	require.Eventually(t, func() bool {
		_, status, _ := cachedOVProbeDevices()
		return status == ovProbeInFlight
	}, time.Second, 10*time.Millisecond)
	assert.Equal(t, OVProbeStatusInFlight, OpenVINORuntimeSnapshot().ProbeStatus)

	// A status reader must answer immediately, and answer false, while the
	// probe child is still running.
	begin := time.Now()
	assert.False(t, OpenVINOHasDevice("GPU"))
	assert.Less(t, time.Since(begin), 500*time.Millisecond, "reader blocked behind the probe child")

	<-done
	assert.Equal(t, 1, calls.count())
}

// markOVCoreLoadedForTest makes the package believe InitOpenVINO loaded the core
// from libraryPath (loaded=true) or that no core is loaded (loaded=false),
// restoring the previous state at cleanup. No real library is loaded.
func markOVCoreLoadedForTest(t *testing.T, loaded bool, libraryPath string) {
	t.Helper()
	ovInitMu.Lock()
	prevInit, prevPath := ovInitialized, ovInitPath
	ovInitialized, ovInitPath = loaded, libraryPath
	ovInitMu.Unlock()
	t.Cleanup(func() {
		ovInitMu.Lock()
		ovInitialized, ovInitPath = prevInit, prevPath
		ovInitMu.Unlock()
	})
}

// TestOpenVINOHasDeviceNeverProbesOrEnumeratesBeforeProbe pins that a status
// reader on a host whose core is loaded but never probed (the explicit-CPU plan
// path) answers false without launching a probe child: it must neither block on
// a child nor fall back to the in-process driver walk (issue #4236).
func TestOpenVINOHasDeviceNeverProbesOrEnumeratesBeforeProbe(t *testing.T) {
	calls := fakeOVProbeChild(t, ovProbeModeOK)
	markOVCoreLoadedForTest(t, true, "libopenvino_c.so")

	assert.False(t, OpenVINOHasDevice("GPU"))
	assert.False(t, OpenVINOHasDevice("CPU"))
	assert.Equal(t, 0, calls.count(), "a status reader must not launch the probe child")
}

// ovInProcessEnumerationAllowed names the only function in this package allowed
// to call ov.AvailableDevices: the probe child, which enumerates in a separate
// process precisely so a driver fault cannot abort BirdNET-Go (issue #4236).
const ovInProcessEnumerationAllowed = "RunOVProbeChild"

// ovInProcessDeviceQueries names the OpenVINO calls that walk the vendor driver
// stack for a device and so must run only in the probe child: the device
// enumeration and the per-device property reads.
var ovInProcessDeviceQueries = []string{"AvailableDevices", "DeviceProperty"}

// TestOnlyProbeChildEnumeratesInProcess is the structural guard for #4236: a
// behavioural test cannot tell an in-process ov.AvailableDevices call apart
// from "no device" without a real OpenVINO core, so this parses the package's
// non-test sources and fails if any function other than the probe child calls
// it.
func TestOnlyProbeChildEnumeratesInProcess(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)

	var callers []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		require.NoError(t, err)
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if ok && slices.Contains(ovInProcessDeviceQueries, sel.Sel.Name) {
					if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "ov" {
						callers = append(callers, name+":"+fn.Name.Name+":"+sel.Sel.Name)
					}
				}
				return true
			})
		}
	}
	require.NotEmpty(t, callers, "the probe child must still enumerate (guards against a vacuous scan)")
	for _, query := range ovInProcessDeviceQueries {
		assert.Truef(t, slices.ContainsFunc(callers, func(c string) bool { return strings.HasSuffix(c, ":"+query) }),
			"the probe child must still call ov.%s (guards against a vacuous scan)", query)
	}
	for _, c := range callers {
		assert.Containsf(t, c, ":"+ovInProcessEnumerationAllowed+":",
			"%s queries OpenVINO devices in-process; only the probe child may (issue #4236)", c)
	}
}

// TestEnsureOpenVINOProbeRunsChildOnce pins that EnsureOpenVINOProbe probes the
// library the core was loaded from, out of process and once, after which status
// readers answer from the probe.
func TestEnsureOpenVINOProbeRunsChildOnce(t *testing.T) {
	calls := fakeOVProbeChild(t, ovProbeModeOK)
	markOVCoreLoadedForTest(t, true, "/opt/custom/libopenvino_c.so")

	EnsureOpenVINOProbe()
	EnsureOpenVINOProbe()

	if !ov.Supported {
		assert.Equal(t, 0, calls.count(), "without the openvino build tag there is nothing to probe")
		return
	}
	assert.Equal(t, 1, calls.count(), "the verdict is cached, so a second call launches no child")
	ovProbe.mu.Lock()
	_, probedLoadedPath := ovProbe.results["/opt/custom/libopenvino_c.so"]
	ovProbe.mu.Unlock()
	assert.True(t, probedLoadedPath, "the probe must target the library the core was loaded from")
	assert.True(t, OpenVINOHasDevice("GPU"), "readers answer from the probe once it has run")
}

// TestEnsureOpenVINOProbeNoopWithoutCore pins that a host with no OpenVINO core
// loaded never launches a probe child.
func TestEnsureOpenVINOProbeNoopWithoutCore(t *testing.T) {
	calls := fakeOVProbeChild(t, ovProbeModeOK)
	markOVCoreLoadedForTest(t, false, "")

	EnsureOpenVINOProbe()

	assert.Equal(t, 0, calls.count())
}

// TestInitOpenVINORecordsLoadedLibraryPath pins that the path later handed to
// the probe child is the library the loader really bound, not the configured
// string: with nothing configured the loader may have discovered one, and a
// child that received "" would rediscover (or load another) library.
func TestInitOpenVINORecordsLoadedLibraryPath(t *testing.T) {
	const discovered = "/discovered/openvino/libopenvino_c.so"
	for name, tt := range map[string]struct {
		configured string
		loaded     string
		want       string
	}{
		"discovered path replaces empty config": {configured: "", loaded: discovered, want: discovered},
		"configured path is kept":               {configured: "/pinned/lib.so", loaded: "/pinned/lib.so", want: "/pinned/lib.so"},
		"default name load is named":            {configured: "", loaded: "", want: ov.DefaultLibraryName},
	} {
		t.Run(name, func(t *testing.T) {
			markOVCoreLoadedForTest(t, false, "")
			t.Cleanup(func() { ovInitializedSnap.Store(false) })
			origInit, origLoaded := ovInit, ovLoadedLibrary
			t.Cleanup(func() { ovInit, ovLoadedLibrary = origInit, origLoaded })
			ovInit = func(string) error { return nil }
			ovLoadedLibrary = func() (string, bool) { return tt.loaded, true }

			require.NoError(t, InitOpenVINO(tt.configured))

			assert.Equal(t, tt.want, OpenVINOLoadedLibraryPath())
		})
	}
}
