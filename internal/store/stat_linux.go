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
		//nolint:unconvert // the field types differ between architectures
		return uint64(st.Ino), int64(st.Ctim.Sec)*1e9 + int64(st.Ctim.Nsec)
	}
	return 0, 0
}
