package app

import (
	"testing"

	"fx-desktop/internal/workspace"
)

func TestNextReviewShowsAcceptedGitResultAfterPendingFrame(t *testing.T) {
	s, ts := successorPanelFixture(t, "Review", 100)
	if !ts.HasText("400 changed · +400 −0 · main") {
		t.Fatalf("old Review summary missing from fixture")
	}
	ticket := s.workspace.beginGitRead()
	auditStream(s, ts, "while git refresh is pending")
	if !s.workspace.publishGit(ticket, &GitInfo{
		Branch:  "main",
		Changes: []workspace.Change{{Path: "file-000.txt", Kind: "M", Adds: 9}},
	}, nil) {
		t.Fatal("fixture Git result was rejected")
	}
	s.invalidate()
	ts.Frame()
	ts.Frame()
	if !ts.HasText("1 changed · +9 −0 · main") {
		t.Fatalf("Review kept old summary: old=%v new=%v", ts.HasText("400 changed · +400 −0 · main"), ts.HasText("1 changed · +9 −0 · main"))
	}
}

func TestNextReviewCommitKeepsFocusWhenDiffRefreshes(t *testing.T) {
	s, ts := successorPanelFixture(t, "Review", 100)
	if err := ts.Click("Commit message"); err != nil {
		t.Fatal(err)
	}
	ts.Type("first")
	if s.shell.CommitMsg != "first" {
		t.Fatalf("initial commit draft = %q", s.shell.CommitMsg)
	}
	gen, _ := s.workspace.beginReviewRead("file-000.txt")
	s.invalidate()
	ts.Frame()
	ts.Frame()
	if !s.workspace.publishReview(gen, "file-000.txt", []workspace.DiffLine{{Kind: workspace.DiffAdd, Text: "+fresh diff"}}, 0, false, nil) {
		t.Fatal("fixture diff result was rejected")
	}
	s.invalidate()
	ts.Frame()
	ts.Frame()
	if !ts.HasText("+fresh diff") {
		t.Fatal("new diff was not shown")
	}
	ts.Type(" second")
	if got := s.shell.CommitMsg; got != "first second" {
		t.Fatalf("commit draft after fresh diff = %q, want first second", got)
	}
}
