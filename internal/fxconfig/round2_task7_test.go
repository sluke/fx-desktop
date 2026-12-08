package fxconfig

import (
	"slices"
	"testing"
)

func TestRound2Task7IntRejectsSignAndCanonicalizes(t *testing.T) {
	for _, bad := range []string{"-0", "+0", "+10", "-5"} {
		if _, err := SetArgs("max_agent_steps", bad); err == nil {
			t.Errorf("SetArgs(max_agent_steps, %q) succeeded, want error", bad)
		}
	}
	args, err := SetArgs("auto_compact_percent", "00025")
	if err != nil {
		t.Fatalf("SetArgs(auto_compact_percent, 00025): %v", err)
	}
	want := []string{"config", "set", "auto_compact_percent", "25"}
	if !slices.Equal(args, want) {
		t.Fatalf("args = %v, want %v", args, want)
	}
}
