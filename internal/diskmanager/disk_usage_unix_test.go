//go:build linux || darwin || freebsd

package diskmanager

import (
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tphakala/birdnet-go/internal/conf"
)

// TestDiskSpaceInfoFromStatfs verifies that space a non-root process cannot use counts
// neither as used nor as part of the total.
func TestDiskSpaceInfoFromStatfs(t *testing.T) {
	t.Parallel()

	const blockSize = 4096
	tests := []struct {
		name      string
		stat      syscall.Statfs_t
		wantTotal uint64
		wantUsed  uint64
	}{
		{"space left above the root reserve", syscall.Statfs_t{Bsize: blockSize, Blocks: 1000, Bfree: 100, Bavail: 50}, 950 * blockSize, 900 * blockSize},
		{"only the root reserve left", syscall.Statfs_t{Bsize: blockSize, Blocks: 1000, Bfree: 50, Bavail: 0}, 950 * blockSize, 950 * blockSize},
		{"more free blocks than blocks", syscall.Statfs_t{Bsize: blockSize, Blocks: 1000, Bfree: 1001, Bavail: 1001}, 1001 * blockSize, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, DiskSpaceInfo{TotalBytes: tt.wantTotal, UsedBytes: tt.wantUsed}, diskSpaceInfoFromStatfs(&tt.stat))
		})
	}
}

// TestUsageCleanupNotSkippedWhenReserveHidesUsage verifies that root-reserved blocks do
// not keep cleanup from starting: 91% of the blocks are used, but a non-root process has
// used 95.8% of what it can use.
func TestUsageCleanupNotSkippedWhenReserveHidesUsage(t *testing.T) {
	t.Parallel()

	read := func(string) (DiskSpaceInfo, error) {
		return diskSpaceInfoFromStatfs(&syscall.Statfs_t{Bsize: 4096, Blocks: 1000, Bfree: 90, Bavail: 40}), nil
	}
	skip, utilization, err := shouldSkipUsageBasedCleanup(&conf.RetentionSettings{MaxUsage: "95%"}, "clips", read)
	require.NoError(t, err)
	assert.False(t, skip)
	assert.Equal(t, 95, utilization)
}
