//go:build linux

package store

import (
	"io/fs"
	"syscall"
)

// fileID returns the inode and change time (ctime). ctime can't be set by
// user programs, so it catches rewrites that keep size and mtime
// (cp -p, rsync -t, touch -r).
func fileID(fi fs.FileInfo) (uint64, int64) {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Ino), st.Ctim.Sec*1e9 + st.Ctim.Nsec
	}
	return 0, 0
}
