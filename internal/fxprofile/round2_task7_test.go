package fxprofile

import (
	"bytes"
	"testing"
)

func TestRound2Task7ValidPrefixOnlyTrimsIncompleteTail(t *testing.T) {
	earlyInvalid := []byte("\xffhello")
	if got := validPrefix(earlyInvalid); !bytes.Equal(got, earlyInvalid) {
		t.Fatalf("validPrefix(%q) = %q, want unchanged", earlyInvalid, got)
	}
	if got := validPrefix([]byte("\xffa\xe4\xb8")); !bytes.Equal(got, []byte("\xffa")) {
		t.Fatalf("validPrefix = %q, want %q", got, "\xffa")
	}
	if got := validPrefix([]byte("ok中")); !bytes.Equal(got, []byte("ok中")) {
		t.Fatalf("validPrefix complete = %q, want %q", got, "ok中")
	}
}
