package fxlive

import (
	"testing"
)

func TestRound2Task7LeadingDashRejectedAndEmptyStringFallsBackToAlias(t *testing.T) {
	raw := `{
		"sessions": [
			{"id": "-flag-id", "title": "dash"},
			{"id": "   ", "session_id": "real-id", "saved_model": "", "model": "claude-5", "title": "ok"}
		]
	}`
	snap, err := Parse([]byte(raw))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(snap.Agents) != 2 {
		t.Fatalf("agents = %d, want 2", len(snap.Agents))
	}
	if snap.Agents[0].CLIRef != "" {
		t.Fatalf("leading-dash session got CLIRef = %q, want empty", snap.Agents[0].CLIRef)
	}
	if snap.Agents[0].Note == "" {
		t.Fatal("leading-dash session has empty Note")
	}
	if snap.Agents[1].ID != "real-id" {
		t.Fatalf("fallback ID = %q, want real-id", snap.Agents[1].ID)
	}
	if snap.Agents[1].Model != "claude-5" {
		t.Fatalf("fallback Model = %q, want claude-5", snap.Agents[1].Model)
	}
	if snap.Agents[1].CLIRef != "real-id" {
		t.Fatalf("CLIRef = %q, want real-id", snap.Agents[1].CLIRef)
	}
}
