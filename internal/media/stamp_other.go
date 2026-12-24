//go:build !linux && !darwin

package media

import "io/fs"

// changeStamp returns zeros, since the system gives no change time and inode in one common way.
func changeStamp(fs.FileInfo) (int64, uint64) { return 0, 0 }
