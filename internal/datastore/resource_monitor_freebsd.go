//go:build freebsd

package datastore

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/shirou/gopsutil/v3/mem"
	"github.com/shirou/gopsutil/v3/process"
	"golang.org/x/sys/unix"
)

// getMountInfoPlatform finds the mount point and filesystem type on FreeBSD.
func getMountInfoPlatform(path string) (*MountInfo, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}

	var stat unix.Statfs_t
	if err := unix.Statfs(absPath, &stat); err != nil {
		return nil, fmt.Errorf("failed to get filesystem stats: %w", err)
	}

	return &MountInfo{
		MountPoint:     unix.ByteSliceToString(stat.Mntonname[:]),
		FileSystemType: strings.TrimSpace(unix.ByteSliceToString(stat.Fstypename[:])),
	}, nil
}

// getInodeInfoPlatform gets inode information on FreeBSD.
func getInodeInfoPlatform(path string) (*InodeInfo, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return nil, fmt.Errorf("failed to get filesystem stats for %s: %w", path, err)
	}

	var free uint64
	if stat.Ffree > 0 {
		free = uint64(stat.Ffree)
	}

	return &InodeInfo{
		Free:  free,
		Total: stat.Files,
	}, nil
}

// captureMemoryInfo gathers system memory information on FreeBSD.
func captureMemoryInfo() (MemoryInfo, error) {
	info := MemoryInfo{}

	vmStat, err := mem.VirtualMemory()
	if err != nil {
		return info, fmt.Errorf("failed to get virtual memory stats: %w", err)
	}

	info.TotalBytes = vmStat.Total
	info.AvailableBytes = vmStat.Available
	info.UsedBytes = vmStat.Used
	info.UsedPercent = vmStat.UsedPercent

	if swapStat, err := mem.SwapMemory(); err == nil {
		info.SwapTotalBytes = swapStat.Total
		info.SwapUsedBytes = swapStat.Used
	}

	return info, nil
}

// getProcessMemoryUsage gets memory usage for the current process on FreeBSD.
func getProcessMemoryUsage() (*ProcessMemoryUsage, error) {
	proc, err := process.NewProcess(int32(os.Getpid()))
	if err != nil {
		return nil, fmt.Errorf("failed to get process instance: %w", err)
	}

	memInfo, err := proc.MemoryInfo()
	if err != nil {
		return nil, fmt.Errorf("failed to get process memory info: %w", err)
	}

	return &ProcessMemoryUsage{
		ResidentMB: int64(memInfo.RSS / 1024 / 1024),
		VirtualMB:  int64(memInfo.VMS / 1024 / 1024),
	}, nil
}
