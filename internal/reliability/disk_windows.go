package reliability

import "golang.org/x/sys/windows"

func diskSpace(path string) (available, total uint64, err error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, err
	}
	err = windows.GetDiskFreeSpaceEx(p, &available, &total, nil)
	return
}
