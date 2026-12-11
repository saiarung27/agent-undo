//go:build darwin

package store

import (
	"io/fs"
	"syscall"
)

func fileID(fi fs.FileInfo) (uint64, int64) {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Ino), st.Ctimespec.Sec*1e9 + st.Ctimespec.Nsec
	}
	return 0, 0
}
