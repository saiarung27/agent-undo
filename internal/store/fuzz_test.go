package store

import (
	"bytes"
	"testing"
)

// A damaged manifest must be rejected, never crash or exhaust memory.
func FuzzDecodeManifest(f *testing.F) {
	var buf bytes.Buffer
	encodeManifest(&buf, []Entry{{Path: "a", Type: "f", Hash: "00", Size: 1}, {Path: "a/b", Type: "d"}})
	f.Add(buf.Bytes())
	f.Add(append(append([]byte{}, manifestMagic...), 0xff, 0xff, 0xff, 0x1f))
	f.Fuzz(func(t *testing.T, b []byte) {
		decodeManifest(bytes.NewReader(b))
	})
}
