// disk_usage.go - Common definitions for disk usage calculations

package diskmanager

// percentScale converts a fraction to percent.
const percentScale = 100

// DiskSpaceInfo holds the disk space a process without root privileges can use.
type DiskSpaceInfo struct {
	TotalBytes uint64 // UsedBytes plus the space still available
	UsedBytes  uint64
}

// usagePercent returns the used share of the disk in percent: 0 for a filesystem that
// reports no size, and exactly 100 for a full one whatever its size. It multiplies before
// dividing: 57/100*100 is just below 57 in floating point and would miss a 57% threshold.
func (d DiskSpaceInfo) usagePercent() float64 {
	if d.TotalBytes == 0 {
		return 0
	}
	if d.UsedBytes >= d.TotalBytes {
		return percentScale
	}
	return float64(d.UsedBytes) * percentScale / float64(d.TotalBytes)
}

// GetDiskUsage returns the disk usage percentage for the given path, based on the
// same reading as GetDetailedDiskUsage.
func GetDiskUsage(path string) (float64, error) {
	info, err := GetDetailedDiskUsage(path)
	if err != nil {
		return 0, err
	}
	return info.usagePercent(), nil
}
