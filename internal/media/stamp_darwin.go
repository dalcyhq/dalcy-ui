package media

import (
	"io/fs"
	"syscall"
)

// changeStamp returns the change time of the file st describes, in Unix nanoseconds, and its inode.
func changeStamp(st fs.FileInfo) (int64, uint64) {
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0
	}
	return syscall.TimespecToNsec(sys.Ctimespec), sys.Ino
}
