package fxbin

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParseIdentityExactAndInexact(t *testing.T) {
	exact := ParseIdentity("fx v0.0.19")
	if !exact.Exact || !exact.AtLeast(0, 0, 19) || exact.AtLeast(0, 0, 20) || exact.Label != "fx v0.0.19" {
		t.Fatalf("exact = %+v", exact)
	}
	if got := ParseIdentity("0.0.18"); !got.Exact || got.AtLeast(0, 0, 19) || !got.AtLeast(0, 0, 18) || got.Label != "fx v0.0.18" {
		t.Fatalf("0.0.18 = %+v", got)
	}
	dev := ParseIdentity("fx v0.0.19-dev")
	if dev.Exact || dev.AtLeast(0, 0, 19) || !dev.Known {
		t.Fatalf("dev build must stay inexact: %+v", dev)
	}
	custom := ParseIdentity("built locally")
	if custom.Known || custom.Exact || custom.AtLeast(0, 0, 0) || custom.Label != "fx vbuilt locally" {
		t.Fatalf("custom = %+v", custom)
	}
}

func TestIdentityFileStampChangesWhenTheFileIsReplaced(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fx")
	if err := os.WriteFile(path, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	first := ParseIdentity("0.0.18").WithFile(path, info)
	time.Sleep(time.Millisecond)
	if err := os.WriteFile(path, []byte("new-bytes"), 0o755); err != nil {
		t.Fatal(err)
	}
	info, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	second := ParseIdentity("0.0.19").WithFile(path, info)
	if first.Same(second) {
		t.Fatal("replacing the file kept the previous identity")
	}
	if second.Label != "fx v0.0.19" || !second.AtLeast(0, 0, 19) {
		t.Fatalf("second = %+v", second)
	}
}
