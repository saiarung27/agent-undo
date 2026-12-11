package cli

import (
	"reflect"
	"testing"
)

func TestFlagsFirst(t *testing.T) {
	cases := []struct{ in, want []string }{
		{[]string{"3", "--dry-run"}, []string{"--dry-run", "--", "3"}},
		{[]string{"1", "-y", "--url", "postgres://x"}, []string{"-y", "--url", "postgres://x", "--", "1"}},
		{[]string{"2", "src", "--", "-weird-file"}, []string{"--", "2", "src", "-weird-file"}},
	}
	for _, c := range cases {
		if got := flagsFirst(c.in, "url"); !reflect.DeepEqual(got, c.want) {
			t.Errorf("flagsFirst(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestHuman(t *testing.T) {
	for n, want := range map[int64]string{512: "512 B", 2048: "2.0 KB", 5 << 20: "5.0 MB", 3 << 30: "3.0 GB"} {
		if got := human(n); got != want {
			t.Errorf("human(%d) = %q", n, got)
		}
	}
}
