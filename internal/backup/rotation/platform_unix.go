//go:build unix

package rotation

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func fileID(_ *os.File, info os.FileInfo) (uint64, uint64, error) {
	stat := info.Sys().(*syscall.Stat_t)
	if info.Mode().IsRegular() && stat.Nlink != 1 {
		return 0, 0, errors.New("hard-linked files cannot be rotated")
	}
	return uint64(stat.Dev), uint64(stat.Ino), nil
}

func lock(f *os.File) error {
	return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
}
