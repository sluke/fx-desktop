package fxbin

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestRound2Task6ExtractRejectsCorruptGzipTrailer(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "fx")
	if err := os.WriteFile(dest, []byte("original-good-binary"), 0o755); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	payload := []byte("#!/bin/sh\necho new\n")
	if err := tw.WriteHeader(&tar.Header{
		Name:     "fx",
		Mode:     0o755,
		Size:     int64(len(payload)),
		Typeflag: tar.TypeReg,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	raw := buf.Bytes()
	// Flip a bit in the gzip CRC32 trailer (last 8 bytes are CRC32 + ISIZE).
	raw[len(raw)-6] ^= 0xff

	archivePath := filepath.Join(dir, "fx.tar.gz")
	if err := os.WriteFile(archivePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := extractFxBinary(archivePath, dest); err == nil {
		t.Fatal("extractFxBinary accepted gzip archive with corrupted CRC32 trailer")
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "original-good-binary" {
		t.Fatalf("existing binary overwritten on corrupt archive: %q", got)
	}
}

func TestRound2Task6DefaultHTTPClientHasTimeoutAndMissingBinaryNoFallback(t *testing.T) {
	if defaultInstallHTTPClient.Timeout != DefaultHTTPTimeout {
		t.Fatalf("defaultInstallHTTPClient.Timeout = %v, want %v", defaultInstallHTTPClient.Timeout, DefaultHTTPTimeout)
	}
	_, err := VersionContext(context.Background(), filepath.Join(t.TempDir(), "does-not-exist"))
	if err == nil {
		t.Fatal("expected error for missing binary")
	}
	if !Unrunnable(err) {
		t.Fatalf("expected missing binary to be Unrunnable, got err=%v", err)
	}
}
