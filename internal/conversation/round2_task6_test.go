package conversation

import (
	"strings"
	"testing"
)

func TestRound2Task6TruncateNegativeLimitDoesNotPanic(t *testing.T) {
	if got := Truncate("", -5); got != "" {
		t.Fatalf("Truncate empty with negative limit = %q, want empty", got)
	}
	got := Truncate("hello", -10)
	if !strings.Contains(got, "truncated") {
		t.Fatalf("Truncate non-empty with negative limit = %q, want truncated marker", got)
	}
}
