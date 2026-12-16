package rotation

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func fileID(f *os.File, _ os.FileInfo) (uint64, uint64, error) {
	var stat windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &stat); err != nil {
		return 0, 0, err
	}
	if stat.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || stat.NumberOfLinks != 1 {
		return 0, 0, errors.New("reparse points and hard links cannot be rotated")
	}
	return uint64(stat.VolumeSerialNumber), uint64(stat.FileIndexHigh)<<32 | uint64(stat.FileIndexLow), nil
}

func lock(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
}
