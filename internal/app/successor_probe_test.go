package app

import (
	"fmt"
	"path/filepath"
	"testing"

	"fx-desktop/internal/workspace"

	"github.com/egoist/mygo/ui"
)

func TestSuccessorCrossBreakpointPreservesSelection(t *testing.T) {
	s, ts := auditMountedChat(t, 100)
	ts.Resize(1280, 800)
	ts.Frame()
	if _, ok := ts.Find("Refresh files"); !ok {
		t.Fatal("fixture did not show Files")
	}
	if err := ts.Click("Message fx"); err != nil {
		t.Fatal(err)
	}
	ts.Type("abcdef")
	ts.Key(0, ui.KeyLeft)
	ts.Key(ui.Shift, ui.KeyLeft)
	ts.Resize(720, 480)
	ts.Frame()
	ts.Frame()
	if _, ok := ts.Find("Refresh files"); ok {
		t.Fatal("Files did not yield at the breakpoint")
	}
	ts.Type("X")
	if got := s.chatUI.Draft; got != "abcdXf" {
		t.Fatalf("draft after crossing Files breakpoint = %q, want abcdXf", got)
	}
}

func successorPanelFixture(tb testing.TB, panel string, rows int) (*ProjectWindow, *ui.Tester) {
	tb.Helper()
	s, ts := auditMountedChat(tb, rows)
	s.workspace.waitFileReads()
	const count = 400
	files := newFileBrowser()
	files.read[s.project] = true
	var changes []workspace.Change
	for i := 0; i < count; i++ {
		name := fmt.Sprintf("file-%03d.txt", i)
		files.entries[s.project] = append(files.entries[s.project], fileEntry{name: name})
		changes = append(changes, workspace.Change{Path: name, Kind: "M", Adds: 1})
	}
	s.workspace.mu.Lock()
	s.workspace.files = files
	s.workspace.git = &GitInfo{Branch: "main", Changes: changes}
	s.workspace.reviewPath = changes[0].Path
	for i := 0; i < 240; i++ {
		s.workspace.reviewDiff = append(s.workspace.reviewDiff, workspace.DiffLine{Kind: workspace.DiffAdd, Text: fmt.Sprintf("+changed line %03d", i)})
	}
	s.workspace.mu.Unlock()

	width := float32(1000)
	s.shell.ReviewOpen = panel == "Review"
	s.shell.InspectorOpen = panel == "Files"
	switch panel {
	case "Files":
		width += 284
	case "Review":
		width += 420
	}
	ts.Resize(width, 800)
	s.invalidate()
	ts.Frame()
	ts.Frame()
	return s, ts
}

func TestSuccessorReviewCommitKeepsFocusAcrossTextDelta(t *testing.T) {
	s, ts := successorPanelFixture(t, "Review", 100)
	if err := ts.Click("Commit message"); err != nil {
		t.Fatal(err)
	}
	ts.Type("first")
	if s.shell.CommitMsg != "first" {
		t.Fatalf("initial commit text = %q", s.shell.CommitMsg)
	}
	auditStream(s, ts, "updated reply")
	ts.Type(" second")
	if s.shell.CommitMsg != "first second" || s.chatUI.Draft != "" {
		t.Fatalf("after delta commit = %q, draft = %q; want first second, empty", s.shell.CommitMsg, s.chatUI.Draft)
	}
}

func TestSuccessorFilesKeepsScrollAcrossTextDelta(t *testing.T) {
	s, ts := successorPanelFixture(t, "Files", 100)
	list, ok := ts.Find("Workspace files")
	if !ok {
		t.Fatal("Files list not mounted")
	}
	ts.Scroll(list.Center(), 0, 960)
	ts.Frame()
	anchor := filepath.Join(s.project, "file-050.txt")
	before, ok := ts.Find(anchor)
	if !ok || before.Y < list.Y || before.Y >= list.Y+list.H {
		t.Fatalf("fixture failed to scroll to anchor: %v (%t), list=%v", before, ok, list)
	}
	auditStream(s, ts, "updated reply")
	after, visible := ts.Find(anchor)
	if !visible || after.Y != before.Y {
		t.Fatalf("after delta anchor = %v (%t), want y=%v", after, visible, before.Y)
	}
}

func BenchmarkSuccessorMountedPanels(b *testing.B) {
	for _, panel := range []string{"Hidden", "Files", "Review"} {
		b.Run(panel, func(b *testing.B) {
			s, ts := successorPanelFixture(b, panel, 10000)
			s.chatUI.List.ScrollToEnd()
			ts.Frame()
			ts.Frame()
			composer, ok := ts.Find("Message fx")
			if !ok {
				b.Fatal("composer is missing")
			}
			if (panel == "Files") != ts.HasText("Context & Memory") || (panel == "Review") != ts.HasText("Commit message") {
				b.Fatal("unexpected active panel")
			}
			b.ReportAllocs()
			for i := 0; b.Loop(); i++ {
				text := "Audit stream A"
				if i%2 == 1 {
					text = "Audit stream B"
				}
				auditStream(s, ts, text)
			}
			b.ReportMetric(float64(composer.W), "composer-DIP")
		})
	}
}