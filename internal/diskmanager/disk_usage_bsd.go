//go:build darwin || freebsd

package diskmanager

import "syscall"

// statfsBlockSize returns the size in bytes of the blocks statfs counts in. Darwin and
// FreeBSD count in Bsize and report the preferred I/O size separately, as Iosize.
func statfsBlockSize(stat *syscall.Statfs_t) int64 {
	return int64(stat.Bsize)
}
