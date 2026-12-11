//go:build !linux && !darwin

package store

import "io/fs"

// On other systems only size and mtime identify an unchanged file, and
// files modified in the last few seconds are always re-hashed.
func fileID(fi fs.FileInfo) (uint64, int64) { return 0, 0 }
