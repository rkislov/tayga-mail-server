//go:build linux || darwin || freebsd

package reliability

import (
	"math/bits"

	"golang.org/x/sys/unix"
)

func diskSpace(path string) (available, total uint64, err error) {
	var fs unix.Statfs_t
	if err := unix.Statfs(path, &fs); err != nil {
		return 0, 0, err
	}
	// Bavail excludes blocks reserved for root. Some filesystems report
	// negative availability when already using reserved space.
	free := uint64(fs.Bavail)
	if int64(free) < 0 {
		free = 0
	}
	if fs.Bsize <= 0 {
		return 0, 0, unix.EINVAL
	}
	hi, total := bits.Mul64(uint64(fs.Blocks), uint64(fs.Bsize))
	if hi != 0 || free > uint64(fs.Blocks) {
		return 0, 0, unix.EOVERFLOW
	}
	return free * uint64(fs.Bsize), total, nil
}
