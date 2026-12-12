package diskmanager

import (
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestDiskSpaceInfoCountsFragments verifies that block counts are converted with the
// fragment size when it differs from the preferred I/O size. TestDiskSpaceInfoFromStatfs
// covers a filesystem that reports no fragment size.
func TestDiskSpaceInfoCountsFragments(t *testing.T) {
	t.Parallel()

	stat := syscall.Statfs_t{Bsize: 1 << 20, Frsize: 4096, Blocks: 1000, Bfree: 100, Bavail: 50}
	assert.Equal(t, DiskSpaceInfo{TotalBytes: 950 * 4096, UsedBytes: 900 * 4096}, diskSpaceInfoFromStatfs(&stat))
}
