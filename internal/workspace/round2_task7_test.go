package workspace

import "testing"

func TestRound2Task7ValidUTF8PrefixOnlyTrimsIncompleteTail(t *testing.T) {
	// Invalid byte early in the string must NOT chop valid ASCII bytes off the end.
	earlyInvalid := "\xffhello"
	if got := validUTF8Prefix(earlyInvalid); got != earlyInvalid {
		t.Fatalf("validUTF8Prefix(%q) = %q, want unchanged", earlyInvalid, got)
	}
	// Incomplete 3-byte Chinese rune ('中' = E4 B8 AD) at the end IS trimmed.
	if got := validUTF8Prefix("\xffa\xe4\xb8"); got != "\xffa" {
		t.Fatalf("validUTF8Prefix = %q, want %q", got, "\xffa")
	}
	if got := validUTF8Prefix("a\xf0\x9f\x98"); got != "a" {
		t.Fatalf("validUTF8Prefix 4-byte partial = %q, want %q", got, "a")
	}
	if got := validUTF8Prefix("a中"); got != "a中" {
		t.Fatalf("validUTF8Prefix complete rune = %q, want %q", got, "a中")
	}
}
