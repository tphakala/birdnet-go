//go:build linux || darwin || freebsd

package diskmanager

import (
	"fmt"
	"syscall"
	"time"

	"github.com/tphakala/birdnet-go/internal/errors"
)

// GetAvailableSpace returns the available disk space in bytes
func GetAvailableSpace(baseDir string) (uint64, error) {
	var stat syscall.Statfs_t
	err := syscall.Statfs(baseDir, &stat)
	if err != nil {
		return 0, err
	}

	// Validate that the block size is positive to avoid overflow when converting to uint64
	if blockSize := statfsBlockSize(&stat); blockSize <= 0 {
		return 0, fmt.Errorf("diskmanager: invalid block size %d from filesystem", blockSize)
	}
	info := diskSpaceInfoFromStatfs(&stat)
	return info.TotalBytes - info.UsedBytes, nil
}

// GetDetailedDiskUsage returns the used and usable disk space, see DiskSpaceInfo, of the filesystem containing path.
func GetDetailedDiskUsage(path string) (DiskSpaceInfo, error) {
	startTime := time.Now()
	defer func() {
		// Always record disk check duration, even on error
		if m := getMetrics(); m != nil {
			m.RecordDiskCheckDuration(time.Since(startTime).Seconds())
		}
	}()

	var stat syscall.Statfs_t
	err := syscall.Statfs(path, &stat)
	if err != nil {
		descriptiveErr := errors.Newf("diskmanager: failed to get detailed disk statistics: %w", err).
			Component("diskmanager").
			Category(errors.CategoryDiskUsage).
			Timing("detailed_disk_usage_check", time.Since(startTime)).
			Build()
		return DiskSpaceInfo{}, descriptiveErr
	}

	// Validate that the block size is positive to avoid overflow when converting to uint64
	if blockSize := statfsBlockSize(&stat); blockSize <= 0 {
		descriptiveErr := errors.Newf("diskmanager: invalid block size %d from filesystem", blockSize).
			Component("diskmanager").
			Category(errors.CategoryDiskUsage).
			Context("bsize", blockSize).
			Timing("detailed_disk_usage_check", time.Since(startTime)).
			Build()
		return DiskSpaceInfo{}, descriptiveErr
	}

	return diskSpaceInfoFromStatfs(&stat), nil
}

// diskSpaceInfoFromStatfs converts block counts to bytes. The total is used plus
// available space, the sum df divides by for its Use% column, not the size of the
// filesystem. Blocks that are neither used nor available, such as the ext4 root reserve
// or the unpaired part of an uneven btrfs RAID1, are left out, so usage reaches 100%
// when a non-root process runs out of space. statfsBlockSize(stat) must be positive.
func diskSpaceInfoFromStatfs(stat *syscall.Statfs_t) DiskSpaceInfo {
	blockSize := uint64(statfsBlockSize(stat))
	// Some filesystems report more free blocks than blocks; used must not wrap around.
	usedBytes := (stat.Blocks - min(stat.Bfree, stat.Blocks)) * blockSize
	// Bavail is signed on FreeBSD and goes negative once usage enters the root reserve.
	// Converting it then would wrap to a huge free space value, so count none instead.
	availableBytes := uint64(max(stat.Bavail, 0)) * blockSize //nolint:unconvert // stat.Bavail is int64 on FreeBSD
	return DiskSpaceInfo{TotalBytes: usedBytes + availableBytes, UsedBytes: usedBytes}
}
