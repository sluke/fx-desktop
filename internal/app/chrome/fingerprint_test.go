package chrome

import (
	"strings"
	"testing"
)

func TestFingerprintsZeroAllocsAndSensitivity(t *testing.T) {
	attachments := []Attachment{
		{ID: 1, Name: "a.png"},
		{ID: 2, Name: "b.png"},
	}
	baseAtt := attachmentFingerprint(attachments)
	attachments[0].Name = "c.png"
	if attachmentFingerprint(attachments) == baseAtt {
		t.Fatal("attachmentFingerprint ignored Name change")
	}
	attachments[0].Name = "a.png"

	if allocs := testing.AllocsPerRun(100, func() {
		_ = attachmentFingerprint(attachments)
	}); allocs != 0 {
		t.Fatalf("attachmentFingerprint allocs = %v, want 0", allocs)
	}

	h := Host{
		Active: "s1",
		Sessions: []SessionSummary{
			{ID: "s1", Workspace: "/repo/a", Title: "a", Status: AttentionWorking, Unread: false},
			{ID: "s2", Workspace: "/repo/b", Title: "b", Status: AttentionNeedsApproval},
		},
	}
	baseSide := sidebarFingerprint(h)
	h.Sessions[0].Unread = true
	if sidebarFingerprint(h) == baseSide {
		t.Fatal("sidebarFingerprint ignored Unread change")
	}
	h.Sessions[0].Unread = false
	if allocs := testing.AllocsPerRun(100, func() {
		_ = sidebarFingerprint(h)
	}); allocs != 0 {
		t.Fatalf("sidebarFingerprint allocs = %v, want 0", allocs)
	}

	conv := ConversationHost{
		Ready: true,
		Configs: []ConfigOption{
			{ID: "model", Name: "Model", CurrentValue: "m1", Options: []ConfigChoice{{Value: "m1", Name: "M1"}, {Value: "m2", Name: "M2"}}},
		},
	}
	state := &ConversationState{ConfigOpen: "model"}
	baseCfg := configPanelFingerprint(conv, state)
	conv.Configs[0].CurrentValue = "m2"
	if configPanelFingerprint(conv, state) == baseCfg {
		t.Fatal("configPanelFingerprint ignored CurrentValue change")
	}
	if allocs := testing.AllocsPerRun(100, func() {
		_ = configPanelFingerprint(conv, state)
		_ = composerConfigsFingerprint(conv.Configs)
	}); allocs != 0 {
		t.Fatalf("config fingerprints allocs = %v, want 0", allocs)
	}
}

func TestToolPayloadPreviewAndOmitted(t *testing.T) {
	const limit = 12
	lines := make([]string, 25)
	for i := range lines {
		lines[i] = "line"
	}
	text := strings.Join(lines, "\n")
	preview, omitted := toolPayload(text, limit)
	if omitted != 25-limit {
		t.Fatalf("omitted = %d, want %d", omitted, 25-limit)
	}
	if strings.Count(preview, "\n")+1 != limit {
		t.Fatalf("preview lines = %d, want %d", strings.Count(preview, "\n")+1, limit)
	}
	if allocs := testing.AllocsPerRun(100, func() {
		_, _ = toolPayload(text, limit)
	}); allocs != 0 {
		t.Fatalf("toolPayload allocs = %v, want 0", allocs)
	}
}

func TestSkillMatchesTermsEquivalence(t *testing.T) {
	skill := SkillInfo{Name: "CodeReview", Description: "Audit Go performance and concurrency"}
	for _, q := range []string{"", "go", "code audit", "go rust", "CONCURRENCY review"} {
		terms := strings.Fields(strings.ToLower(strings.TrimSpace(q)))
		if got, want := skillMatchesTerms(skill, terms), skillMatches(skill, q); got != want {
			t.Fatalf("query %q: skillMatchesTerms=%v, skillMatches=%v", q, got, want)
		}
	}
}
