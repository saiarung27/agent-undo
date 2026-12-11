package store

import (
	"bufio"
	"bytes"
	"compress/flate"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// Manifests are stored in a compact binary format: paths are sorted and
// front-coded (each path stores only the part that differs from the one
// before), numbers are varints and hashes are raw bytes. Snapshots are
// additionally deflate-compressed; the per-project index (a copy of the
// newest manifest, read by every hook) is not, so it loads fast.
//
//	magic "OOPSM1\n"
//	uvarint count
//	per entry:
//	  uvarint shared-prefix length, uvarint suffix length, suffix bytes
//	  byte type ('f','d','l','x')
//	  uvarint mode
//	  for 'f': varint size, varint mtime, uvarint inode, varint ctime, 32-byte sha256
//	  for 'l': uvarint length, target bytes
//	uint32 crc-free trailer "END\n" (detects truncated files)
var manifestMagic = []byte("OOPSM1\n")
var manifestEnd = []byte("END\n")

// ErrCorrupt is returned for a manifest that is truncated or malformed.
var ErrCorrupt = errors.New("manifest is corrupt or truncated")

func encodeManifest(w io.Writer, es []Entry) error {
	bw := bufio.NewWriterSize(w, 1<<16)
	var buf [binary.MaxVarintLen64]byte
	uv := func(x uint64) { n := binary.PutUvarint(buf[:], x); bw.Write(buf[:n]) }
	sv := func(x int64) { n := binary.PutVarint(buf[:], x); bw.Write(buf[:n]) }
	bw.Write(manifestMagic)
	uv(uint64(len(es)))
	prev := ""
	for _, e := range es {
		shared := commonPrefix(prev, e.Path)
		uv(uint64(shared))
		uv(uint64(len(e.Path) - shared))
		bw.WriteString(e.Path[shared:])
		prev = e.Path
		bw.WriteByte(e.Type[0])
		uv(uint64(e.Mode))
		switch e.Type {
		case "f":
			sv(e.Size)
			sv(e.MTime)
			uv(e.Ino)
			sv(e.CTime)
			h, err := hex.DecodeString(e.Hash)
			if err != nil || len(h) != 32 {
				return fmt.Errorf("bad hash for %s", e.Path)
			}
			bw.Write(h)
		case "l":
			uv(uint64(len(e.Link)))
			bw.WriteString(e.Link)
		}
	}
	bw.Write(manifestEnd)
	return bw.Flush()
}

func commonPrefix(a, b string) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	i := 0
	for i < n && a[i] == b[i] {
		i++
	}
	return i
}

func decodeManifest(r io.Reader) ([]Entry, error) {
	br := bufio.NewReaderSize(r, 1<<16)
	magic := make([]byte, len(manifestMagic))
	if _, err := io.ReadFull(br, magic); err != nil || !bytes.Equal(magic, manifestMagic) {
		return nil, ErrCorrupt
	}
	n, err := binary.ReadUvarint(br)
	if err != nil || n > 1<<26 {
		return nil, ErrCorrupt
	}
	// n comes from the file: don't let a damaged count allocate gigabytes.
	es := make([]Entry, 0, min(n, 1<<16))
	var prev []byte
	readN := func(k uint64) ([]byte, error) {
		if k > 1<<20 {
			return nil, ErrCorrupt
		}
		b := make([]byte, k)
		_, err := io.ReadFull(br, b)
		return b, err
	}
	for i := uint64(0); i < n; i++ {
		shared, err1 := binary.ReadUvarint(br)
		sl, err2 := binary.ReadUvarint(br)
		if err1 != nil || err2 != nil || shared > uint64(len(prev)) {
			return nil, ErrCorrupt
		}
		suf, err := readN(sl)
		if err != nil {
			return nil, ErrCorrupt
		}
		p := make([]byte, 0, int(shared)+len(suf))
		p = append(append(p, prev[:shared]...), suf...)
		prev = p
		t, err := br.ReadByte()
		if err != nil {
			return nil, ErrCorrupt
		}
		mode, err := binary.ReadUvarint(br)
		if err != nil {
			return nil, ErrCorrupt
		}
		e := Entry{Path: string(p), Type: string([]byte{t}), Mode: fs.FileMode(mode)}
		switch t {
		case 'f':
			var errs [4]error
			e.Size, errs[0] = binary.ReadVarint(br)
			e.MTime, errs[1] = binary.ReadVarint(br)
			e.Ino, errs[2] = binary.ReadUvarint(br)
			e.CTime, errs[3] = binary.ReadVarint(br)
			for _, err := range errs {
				if err != nil {
					return nil, ErrCorrupt
				}
			}
			h, err := readN(32)
			if err != nil {
				return nil, ErrCorrupt
			}
			e.Hash = hex.EncodeToString(h)
		case 'l':
			l, err := binary.ReadUvarint(br)
			if err != nil {
				return nil, ErrCorrupt
			}
			b, err := readN(l)
			if err != nil {
				return nil, ErrCorrupt
			}
			e.Link = string(b)
		case 'd', 'x':
		default:
			return nil, ErrCorrupt
		}
		es = append(es, e)
	}
	end := make([]byte, len(manifestEnd))
	if _, err := io.ReadFull(br, end); err != nil || !bytes.Equal(end, manifestEnd) {
		return nil, ErrCorrupt
	}
	return es, nil
}

// writeAtomic writes a file via a temp file and rename.
func writeAtomic(path string, write func(io.Writer) error) error {
	tmp := filepath.Join(filepath.Dir(path), uniqueName("."+filepath.Base(path)+".tmp-"))
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := write(f); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

func writeManifestFile(path string, es []Entry, compress bool) error {
	return writeAtomic(path, func(w io.Writer) error {
		if !compress {
			return encodeManifest(w, es)
		}
		zw, _ := flate.NewWriter(w, flate.BestSpeed)
		if err := encodeManifest(zw, es); err != nil {
			return err
		}
		return zw.Close()
	})
}

func readManifestFile(path string, compressed bool) ([]Entry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if !compressed {
		return decodeManifest(f)
	}
	zr := flate.NewReader(f)
	defer zr.Close()
	return decodeManifest(zr)
}
