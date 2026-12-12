//go:build linux || darwin || freebsd

package diskmanager

import (
	"fmt"
	"syscall"
	"time"

	"github.com/tphakala/birdnet-go/internal/errors"
)

// GetDiskUsage returns the disk usage percentage for the given path
func GetDiskUsage(path string) (float64, error) {
	startTime := time.Now()
	var stat syscall.Statfs_t
	err := syscall.Statfs(path, &stat)
	if err != nil {
		descriptiveErr := errors.Newf("diskmanager: failed to get disk usage statistics: %w", err).
			Component("diskmanager").
			Category(errors.CategoryDiskUsage).
			Context("path", path).
			Timing("disk_usage_check", time.Since(startTime)).
			Build()
		return 0, descriptiveErr
	}

	// Calculate disk usage percentage
	totalBlocks := stat.Blocks
	freeBlocks := stat.Bfree
	usedBlocks := totalBlocks - freeBlocks
	usagePercent := float64(usedBlocks) / float64(totalBlocks) * 100.0

	return usagePercent, nil
}

// GetAvailableSpace returns the available disk space in bytes
func GetAvailableSpace(baseDir string) (uint64, error) {
	var stat syscall.Statfs_t
	err := syscall.Statfs(baseDir, &stat)
	if err != nil {
		return 0, err
	}

	// Validate that Bsize is positive to avoid overflow when converting to uint64
	if stat.Bsize <= 0 {
		return 0, fmt.Errorf("diskmanager: invalid block size %d from filesystem", stat.Bsize)
	}
	bsize := uint64(stat.Bsize) //nolint:unconvert // Bsize is already uint64 on FreeBSD, but not on Linux or Darwin; validated as positive above
	// Bavail is signed on FreeBSD and goes negative once usage enters the root reserve.
	// Converting it then would wrap to a huge free space value, so report none instead.
	if stat.Bavail > 0 {
		return uint64(stat.Bavail) * bsize, nil //nolint:unconvert // stat.Bavail is int64 on FreeBSD
	}
	return 0, nil
}

// GetDetailedDiskUsage returns the total and used disk space in bytes for the filesystem containing the given path.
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
			Context("path", path).
			Timing("detailed_disk_usage_check", time.Since(startTime)).
			Build()
		return DiskSpaceInfo{}, descriptiveErr
	}

	// Validate that Bsize is positive to avoid overflow when converting to uint64
	if stat.Bsize <= 0 {
		descriptiveErr := errors.Newf("diskmanager: invalid block size %d from filesystem", stat.Bsize).
			Component("diskmanager").
			Category(errors.CategoryDiskUsage).
			Context("path", path).
			Context("bsize", stat.Bsize).
			Timing("detailed_disk_usage_check", time.Since(startTime)).
			Build()
		return DiskSpaceInfo{}, descriptiveErr
	}

	bsize := uint64(stat.Bsize) //nolint:unconvert // Bsize is already uint64 on FreeBSD, but not on Linux or Darwin; validated as positive above
	totalBytes := stat.Blocks * bsize
	// Space available to a non-root user. See GetAvailableSpace for the Bavail check.
	var freeBytes uint64
	if stat.Bavail > 0 {
		freeBytes = uint64(stat.Bavail) * bsize //nolint:unconvert // stat.Bavail is int64 on FreeBSD
	}
	usedBytes := totalBytes - freeBytes

	return DiskSpaceInfo{
		TotalBytes: totalBytes,
		UsedBytes:  usedBytes,
	}, nil
}
