//go:build windows

package diskmanager

import (
	"fmt"
	"syscall"
	"time"
	"unsafe"

	"github.com/tphakala/birdnet-go/internal/errors"
)

// GetDetailedDiskUsage returns the used and usable disk space, see DiskSpaceInfo, of the filesystem containing path.
func GetDetailedDiskUsage(path string) (DiskSpaceInfo, error) {
	startTime := time.Now()
	defer func() {
		// Always record disk check duration, even on error
		if m := getMetrics(); m != nil {
			m.RecordDiskCheckDuration(time.Since(startTime).Seconds())
		}
	}()

	utf16Path, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return DiskSpaceInfo{}, errors.Newf("diskmanager: failed to convert path to UTF16: %w", err).
			Component("diskmanager").
			Category(errors.CategoryDiskUsage).
			Timing("detailed_disk_usage_check", time.Since(startTime)).
			Context("operation", "utf16_conversion"). // After Timing, which sets its own operation
			Build()
	}

	h := syscall.MustLoadDLL("kernel32.dll")
	c := h.MustFindProc("GetDiskFreeSpaceExW")

	var freeBytesAvailable, totalNumberOfBytes int64

	// The last argument, the free bytes of the whole volume, is optional.
	ret, _, err := c.Call(uintptr(unsafe.Pointer(utf16Path)),
		uintptr(unsafe.Pointer(&freeBytesAvailable)),
		uintptr(unsafe.Pointer(&totalNumberOfBytes)),
		0)

	if ret == 0 {
		descriptiveErr := errors.New(fmt.Errorf("diskmanager: failed to get Windows detailed disk usage: %w", err)).
			Component("diskmanager").
			Category(errors.CategoryDiskUsage).
			Context("path", path).
			Context("operation", "get_detailed_disk_usage").
			Timing("detailed_disk_usage_check", time.Since(startTime)).
			Build()
		return DiskSpaceInfo{}, descriptiveErr
	}

	// Both numbers are limited to the user's quota, if there is one.
	usedBytes := uint64(totalNumberOfBytes - min(freeBytesAvailable, totalNumberOfBytes))

	return DiskSpaceInfo{
		TotalBytes: uint64(totalNumberOfBytes),
		UsedBytes:  usedBytes,
	}, nil
}

// GetAvailableSpace returns the available disk space in bytes
func GetAvailableSpace(baseDir string) (uint64, error) {
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	getDiskFreeSpaceEx := kernel32.NewProc("GetDiskFreeSpaceExW")

	var freeBytesAvailable, totalNumberOfBytes, totalNumberOfFreeBytes int64

	utf16Path, err := syscall.UTF16PtrFromString(baseDir)
	if err != nil {
		return 0, err
	}

	_, _, err = getDiskFreeSpaceEx.Call(
		uintptr(unsafe.Pointer(utf16Path)),
		uintptr(unsafe.Pointer(&freeBytesAvailable)),
		uintptr(unsafe.Pointer(&totalNumberOfBytes)),
		uintptr(unsafe.Pointer(&totalNumberOfFreeBytes)),
	)
	if err != syscall.Errno(0) {
		return 0, err
	}

	return uint64(freeBytesAvailable), nil
}
