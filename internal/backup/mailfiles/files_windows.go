package mailfiles

import (
	"os"

	"golang.org/x/sys/windows"
)

const readFlags = os.O_RDONLY

func singleLink(f *os.File, _ os.FileInfo) bool {
	var st windows.ByHandleFileInformation
	return windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &st) == nil &&
		st.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0 && st.NumberOfLinks == 1
}
