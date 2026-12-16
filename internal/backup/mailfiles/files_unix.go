//go:build unix

package mailfiles

import (
	"os"
	"syscall"
)

// Do not block if a regular file is replaced with a FIFO during open.
const readFlags = os.O_RDONLY | syscall.O_NONBLOCK

func singleLink(_ *os.File, info os.FileInfo) bool {
	return info.Sys().(*syscall.Stat_t).Nlink == 1
}
