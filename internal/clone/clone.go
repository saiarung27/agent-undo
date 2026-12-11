// Package clone copies files using the cheapest method the OS offers:
// copy-on-write clones (APFS clonefile, Linux FICLONE reflinks on
// btrfs/XFS/bcachefs) and a plain streaming copy everywhere else.
package clone

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
)

// File copies src to dst (dst must not exist) and returns the sha256 of
// the bytes that ended up in dst. The returned bool reports whether a
// copy-on-write clone was used.
func File(src, dst string, perm os.FileMode) (sum string, cow bool, err error) {
	if cloneFile(src, dst) == nil {
		sum, err = HashFile(dst)
		if err != nil {
			os.Remove(dst)
			return "", false, err
		}
		_ = os.Chmod(dst, perm)
		return sum, true, nil
	}
	sum, err = copyFile(src, dst, perm)
	return sum, false, err
}

func copyFile(src, dst string, perm os.FileMode) (string, error) {
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm|0o200)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(out, h), in); err != nil {
		out.Close()
		os.Remove(dst)
		return "", err
	}
	if err := out.Close(); err != nil {
		os.Remove(dst)
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// HashFile returns the hex sha256 of a file's contents.
func HashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Plain copies src to dst without trying copy-on-write. Used for restores
// onto filesystems where the store and the project live apart.
func Plain(src, dst string, perm os.FileMode) error {
	if cloneFile(src, dst) == nil {
		return os.Chmod(dst, perm)
	}
	_, err := copyFile(src, dst, perm)
	return err
}
