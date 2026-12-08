package app

import (
	"fmt"
	"path/filepath"
	"testing"

	"fx-desktop/internal/app/chrome"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func auditMountedChat(tb testing.TB, rows int) (*ProjectWindow, *ui.Tester) {
	tb.Helper()
	home := tb.TempDir()
	tb.Setenv("HOME", home)
	tb.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	tb.Setenv("FX_HOME", "")
	tb.Setenv("FX_DESKTOP_FX_PATH", "")
	tb.Setenv("PATH", filepath.Join(home, "empty-path"))
	project := tb.TempDir()
	c := NewCoordinator()
	s := &ProjectWindow{coord: c, project: project, shell: chrome.DefaultShell()}
	chat := &chatSession{ready: true, busy: true, sessionID: "audit", changed: s.invalidate, chatChanged: s.invalidateChat, transcriptSeq: 1}
	for i := 0; i < rows; i++ {
		chat.messages = append(chat.messages, chrome.ChatMessage{
			ID: uint64(i + 1), Version: 1, Role: "assistant", Text: fmt.Sprintf("Audit row %05d", i), Done: i < rows-1,
		})
	}
	s.chat = chat
	ts := ui.NewTester(s.mountView, 1000, 720)
	ts.Frame()
	return s, ts
}

func auditStream(s *ProjectWindow, ts *ui.Tester, text string) {
	s.chat.mu.Lock()
	last := len(s.chat.messages) - 1
	s.chat.messages[last].Text = text
	s.chat.markMessageDirtyLocked(last)
	s.chat.mu.Unlock()
	s.chat.invalidateChat()
	ts.Frame()
	ts.Frame()
}

func TestAuditStreamPreservesSelection(t *testing.T) {
	s, ts := auditMountedChat(t, 100)
	if err := ts.Click("Message fx"); err != nil {
		t.Fatal(err)
	}
	ts.Type("abcdef")
	ts.Key(0, ui.KeyLeft)
	ts.Key(ui.Shift, ui.KeyLeft)
	auditStream(s, ts, "Audit stream")
	ts.Type("X")
	if got := s.chatUI.Draft; got != "abcdXf" {
		t.Fatalf("draft after replacing selection across stream frame = %q; want abcdXf", got)
	}
}

func TestAuditStreamPreservesTranscriptAnchor(t *testing.T) {
	s, ts := auditMountedChat(t, 100)
	s.chatUI.List.ScrollTo(8, style.Start)
	ts.Frame()
	ts.Frame()
	before, ok := ts.Find("Audit row 00008")
	if !ok {
		t.Fatal("history row is not visible before streaming")
	}
	auditStream(s, ts, "Audit stream")
	after, ok := ts.Find("Audit row 00008")
	if !ok || before.Y != after.Y {
		t.Fatalf("reading anchor moved: before y=%v, after y=%v visible=%v", before.Y, after.Y, ok)
	}
}

func TestAuditIdlePreservesInteraction(t *testing.T) {
	s, ts := auditMountedChat(t, 100)
	s.chatUI.List.ScrollTo(8, style.Start)
	ts.Frame()
	ts.Frame()
	before, ok := ts.Find("Audit row 00008")
	if !ok {
		t.Fatal("history row is not visible before the idle frame")
	}
	if err := ts.Click("Message fx"); err != nil {
		t.Fatal(err)
	}
	ts.Type("abcdef")
	ts.Key(0, ui.KeyLeft)
	ts.Key(ui.Shift, ui.KeyLeft)
	ts.Frame()
	ts.Frame()
	ts.Type("X")
	if got := s.chatUI.Draft; got != "abcdXf" {
		t.Fatalf("draft after idle frame = %q; want abcdXf", got)
	}
	after, ok := ts.Find("Audit row 00008")
	if !ok || before.Y != after.Y {
		t.Fatalf("reading anchor moved in an idle frame: before y=%v, after y=%v visible=%v", before.Y, after.Y, ok)
	}
}

func BenchmarkAuditMountedChatStream(b *testing.B) {
	benchmarkAuditMountedChatStream(b, true)
}

func BenchmarkAuditMountedChatStreamSidebarClosed(b *testing.B) {
	benchmarkAuditMountedChatStream(b, false)
}

func benchmarkAuditMountedChatStream(b *testing.B, sidebarOpen bool) {
	for _, rows := range []int{100, 1000, 10000} {
		name := fmt.Sprint(rows)
		if !sidebarOpen {
			name += "_sidebarClosed"
		}
		b.Run(name, func(b *testing.B) {
			s, ts := auditMountedChat(b, rows)
			s.shell.SidebarOpen = sidebarOpen
			b.ReportAllocs()
			for i := 0; b.Loop(); i++ {
				text := "Audit stream A"
				if i%2 == 1 {
					text = "Audit stream B"
				}
				auditStream(s, ts, text)
			}
		})
	}
}