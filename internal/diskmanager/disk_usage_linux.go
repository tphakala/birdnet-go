package diskmanager

import "syscall"

// statfsBlockSize returns the size in bytes of the blocks statfs counts in. That is the
// fragment size. Bsize is the preferred I/O size, which is larger on some FUSE and virtiofs
// mounts; it is used only when the filesystem reports no fragment size.
func statfsBlockSize(stat *syscall.Statfs_t) int64 {
	if stat.Frsize > 0 {
		return int64(stat.Frsize) //nolint:unconvert // Frsize is int32 on 32-bit Linux
	}
	return int64(stat.Bsize) //nolint:unconvert // Bsize is int32 on 32-bit Linux
}
