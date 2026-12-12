package diskmanager

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/logger/logtest"
	"github.com/tphakala/birdnet-go/internal/observability/metrics"
)

// TestCleanupSummaryNotKeepingUp verifies the primary WARN predicate: a usage
// run that spent its whole time budget while disk usage rose.
func TestCleanupSummaryNotKeepingUp(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		s    cleanupSummary
		want bool
	}{
		// A working drain on a large disk can leave the whole percent unchanged over one
		// run; that must not WARN.
		{"usage, budget stop, usage unchanged", cleanupSummary{stats: cleanupStats{StopReason: stopTimeBudget}, usageBefore: 90, usageAfter: 90, usageThreshold: 80}, false},
		{"usage, budget stop, usage rising within the same whole percent", cleanupSummary{stats: cleanupStats{StopReason: stopTimeBudget}, usageBefore: 90.2, usageAfter: 90.7, usageThreshold: 80}, false},
		{"usage, budget stop, usage rising", cleanupSummary{stats: cleanupStats{StopReason: stopTimeBudget}, usageBefore: 90, usageAfter: 92, usageThreshold: 80}, true},
		{"usage, budget stop, usage falling", cleanupSummary{stats: cleanupStats{StopReason: stopTimeBudget}, usageBefore: 90, usageAfter: 85, usageThreshold: 80}, false},
		{"age policy", cleanupSummary{stats: cleanupStats{StopReason: stopTimeBudget}, usageBefore: unknownUsagePercent, usageAfter: 90, usageThreshold: unknownUsagePercent}, false},
		{"usage not measured after", cleanupSummary{stats: cleanupStats{StopReason: stopTimeBudget}, usageBefore: 90, usageAfter: unknownUsagePercent, usageThreshold: 80}, false},
		{"usage not measured before", cleanupSummary{stats: cleanupStats{StopReason: stopTimeBudget}, usageBefore: unknownUsagePercent, usageAfter: 90, usageThreshold: 80}, false},
		{"settings changed stop", cleanupSummary{stats: cleanupStats{StopReason: stopSettingsChanged}, usageBefore: 90, usageAfter: 90, usageThreshold: 80}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, tt.s.notKeepingUp())
		})
	}
}

// TestCleanupSummaryUsageStillOverTarget verifies the secondary WARN predicate:
// a usage-based run that left the disk at or above its configured target. The predicate must not fire for the age
// policy (no target) or when the final usage could not be measured.
func TestCleanupSummaryUsageStillOverTarget(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		usageAfter     float64
		usageThreshold float64
		want           bool
	}{
		{"over target", 95, 80, true},
		{"exactly at target", 80, 80, true},
		{"under target", 70, 80, false},
		{"no target (age policy)", 95, unknownUsagePercent, false},
		{"zero target treated as not applicable", 95, 0, false},
		{"usage not measured", unknownUsagePercent, 80, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := cleanupSummary{usageAfter: tt.usageAfter, usageThreshold: tt.usageThreshold}
			assert.Equal(t, tt.want, s.usageStillOverTarget())
		})
	}
}

// TestLogCleanupSummaryWarnEmission verifies that logCleanupSummary actually
// emits a WARN for each escalation condition, stays quiet on a healthy run, and
// never logs the unknownUsagePercent (-1) sentinel for a policy without a usage
// target (the age policy). It complements the predicate unit tests by covering
// the emission/routing the predicates feed, not just the decision.
func TestLogCleanupSummaryWarnEmission(t *testing.T) {
	// Not parallel: logtest.Capture swaps the process-global logger.

	t.Run("age summary has no usage fields and does not WARN on a budget stop with progress", func(t *testing.T) {
		s := &cleanupSummary{
			policy: "age", stats: cleanupStats{Scanned: 300, Deleted: 200, BytesFreed: 15, StopReason: stopTimeBudget, MoreWork: true, Batches: 1, RecordsCleared: 200},
			duration:    time.Second,
			usageBefore: unknownUsagePercent, usageAfter: unknownUsagePercent, usageThreshold: unknownUsagePercent,
		}
		out := logtest.Capture(t, func() { logCleanupSummary(s) })
		assert.Contains(t, out, "cleanup run summary")
		assert.Contains(t, out, "stop_reason=time_budget")
		assert.Contains(t, out, "more_work=true")
		assert.Contains(t, out, "batches=1")
		assert.Contains(t, out, "records_cleared=200")
		assert.NotContains(t, out, "level=WARN", "a budget stop with progress is normal during a drain")
		assert.NotContains(t, out, "cap_hit")
		// The age policy has no usage measurement or target, so none of the
		// usage_*_pct fields (which would carry the -1 sentinel) must be logged.
		// Assert the keys are absent rather than the bare "-1" substring, which
		// also occurs in the slog timestamp on many dates/timezones.
		assert.NotContains(t, out, "usage_before_pct", "age policy has no usage measurement to log")
		assert.NotContains(t, out, "usage_after_pct", "age policy has no usage measurement to log")
		assert.NotContains(t, out, "usage_threshold_pct", "age policy has no usage target to log")
	})

	t.Run("usage budget stop with a rising disk emits the not-keeping-up WARN", func(t *testing.T) {
		s := &cleanupSummary{
			policy: "usage", stats: cleanupStats{Scanned: 300, Deleted: 200, StopReason: stopTimeBudget, MoreWork: true},
			duration:    time.Second,
			usageBefore: 95, usageAfter: 96, usageThreshold: 80,
		}
		out := logtest.Capture(t, func() { logCleanupSummary(s) })
		assert.Contains(t, out, "level=WARN")
		assert.Contains(t, out, "disk usage rose during this run")
	})

	t.Run("usage over-target with a follow-up run pending does not WARN", func(t *testing.T) {
		s := &cleanupSummary{
			policy: "usage", stats: cleanupStats{Scanned: 300, Deleted: 200, StopReason: stopTimeBudget, MoreWork: true},
			duration:    time.Second,
			usageBefore: 95, usageAfter: 90, usageThreshold: 80,
		}
		out := logtest.Capture(t, func() { logCleanupSummary(s) })
		assert.Contains(t, out, "cleanup run summary")
		assert.NotContains(t, out, "level=WARN", "the next run is already scheduled, so over-target is expected")
	})

	t.Run("usage over-target after a quit does not WARN", func(t *testing.T) {
		s := &cleanupSummary{
			policy: "usage", stats: cleanupStats{Scanned: 10, Deleted: 2, StopReason: stopQuit},
			duration:    time.Second,
			usageBefore: 95, usageAfter: 90, usageThreshold: 80,
		}
		out := logtest.Capture(t, func() { logCleanupSummary(s) })
		assert.Contains(t, out, "stop_reason=quit")
		assert.NotContains(t, out, "level=WARN", "an interrupted run says nothing about whether the target is reachable")
	})

	t.Run("usage over-target emits WARN with usage fields", func(t *testing.T) {
		s := &cleanupSummary{
			policy: "usage", stats: cleanupStats{Scanned: 10, Deleted: 2, BytesFreed: 2048, StopReason: stopExhausted},
			duration:    time.Second,
			usageBefore: 97, usageAfter: 95.7, usageThreshold: 95.5,
		}
		out := logtest.Capture(t, func() { logCleanupSummary(s) })
		assert.Contains(t, out, "level=WARN", "finishing above target must escalate to WARN")
		assert.Contains(t, out, "at or above the configured target")
		assert.Contains(t, out, "usage_after_pct=95.7")
		assert.Contains(t, out, "usage_threshold_pct=95.5")
	})

	t.Run("healthy usage run does not WARN", func(t *testing.T) {
		s := &cleanupSummary{
			policy: "usage", stats: cleanupStats{Scanned: 10, Deleted: 10, BytesFreed: 4096, StopReason: stopBelowThreshold},
			duration:    time.Second,
			usageBefore: 95, usageAfter: 70, usageThreshold: 80,
		}
		out := logtest.Capture(t, func() { logCleanupSummary(s) })
		assert.Contains(t, out, "cleanup run summary", "the INFO summary is always emitted")
		assert.NotContains(t, out, "level=WARN", "a run that reached target must not escalate")
	})
}

// TestShouldSkipUsageBasedCleanup verifies that cleanup is skipped only while usage is
// below the threshold, at full precision on both sides.
func TestShouldSkipUsageBasedCleanup(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		maxUsage        string
		usedBytes       uint64 // of 1000
		wantSkip        bool
		wantUtilization int
	}{
		// 570/1000*100 is just below 57 in floating point.
		{"exactly at a whole threshold", "57%", 570, false, 57},
		{"just below a whole threshold", "57%", 569, true, 56},
		{"exactly at a fractional threshold", "95.5%", 955, false, 95},
		{"just below a fractional threshold", "95.5%", 954, true, 95},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			read := func(string) (DiskSpaceInfo, error) {
				return DiskSpaceInfo{TotalBytes: 1000, UsedBytes: tt.usedBytes}, nil
			}
			skip, utilization, err := shouldSkipUsageBasedCleanup(&conf.RetentionSettings{MaxUsage: tt.maxUsage}, "clips", read)
			require.NoError(t, err)
			assert.Equal(t, tt.wantSkip, skip)
			assert.Equal(t, tt.wantUtilization, utilization)
		})
	}

	// Multiplying this size by 100 rounds down in floating point.
	t.Run("full disk of a size that rounds down", func(t *testing.T) {
		t.Parallel()
		read := func(string) (DiskSpaceInfo, error) {
			return DiskSpaceInfo{TotalBytes: 360287970189641, UsedBytes: 360287970189641}, nil
		}
		skip, utilization, err := shouldSkipUsageBasedCleanup(&conf.RetentionSettings{MaxUsage: "100%"}, "clips", read)
		require.NoError(t, err)
		assert.False(t, skip)
		assert.Equal(t, 100, utilization)
	})

	// Dividing by a total of 0 would give NaN, which is never below a threshold.
	t.Run("filesystem without a size", func(t *testing.T) {
		t.Parallel()
		read := func(string) (DiskSpaceInfo, error) { return DiskSpaceInfo{}, nil }
		skip, utilization, err := shouldSkipUsageBasedCleanup(&conf.RetentionSettings{MaxUsage: "80%"}, "clips", read)
		require.NoError(t, err)
		assert.True(t, skip)
		assert.Zero(t, utilization)
	})

	// A failed reading must not look like an empty disk, which would skip cleanup.
	t.Run("read error", func(t *testing.T) {
		t.Parallel()
		errRead := errors.NewStd("statfs failed")
		read := func(string) (DiskSpaceInfo, error) { return DiskSpaceInfo{}, errRead }
		skip, _, err := shouldSkipUsageBasedCleanup(&conf.RetentionSettings{MaxUsage: "80%"}, "clips", read)
		require.ErrorIs(t, err, errRead)
		assert.False(t, skip)
	})
}

// TestSkippedCleanupUpdatesDiskGauges verifies that the disk gauges are set when cleanup
// is skipped. On a disk below the threshold nothing else sets them. Not parallel: it
// replaces the package metrics.
func TestSkippedCleanupUpdatesDiskGauges(t *testing.T) {
	registry := prometheus.NewRegistry()
	m, err := metrics.NewDiskManagerMetrics(registry)
	require.NoError(t, err)
	setMetrics := func(m *metrics.DiskManagerMetrics) {
		diskMetricsMu.Lock()
		defer diskMetricsMu.Unlock()
		diskMetrics = m
	}
	previous := getMetrics()
	t.Cleanup(func() { setMetrics(previous) })
	setMetrics(m)

	skip, _, err := shouldSkipUsageBasedCleanup(&conf.RetentionSettings{MaxUsage: "80%"}, "clips",
		func(string) (DiskSpaceInfo, error) { return DiskSpaceInfo{TotalBytes: 1000, UsedBytes: 250}, nil })
	require.NoError(t, err)
	require.True(t, skip)

	families, err := registry.Gather()
	require.NoError(t, err)
	got := map[string]float64{}
	for _, family := range families {
		if gauge := family.GetMetric()[0].GetGauge(); gauge != nil {
			got[family.GetName()] = gauge.GetValue()
		}
	}
	assert.Equal(t, map[string]float64{
		"diskmanager_disk_usage_bytes":            250,
		"diskmanager_disk_total_bytes":            1000,
		"diskmanager_disk_utilization_percentage": 25,
	}, got)
}
