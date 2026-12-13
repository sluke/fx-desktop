package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fx-desktop/internal/app/chrome"
	"fx-desktop/internal/fxcli"
	"fx-desktop/internal/testutil"
)

func TestGoogleAccountCommands(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "  ")
	if geminiAPIKeyAvailable() {
		t.Fatal("empty key reported as present")
	}
	t.Setenv("GEMINI_API_KEY", "fixture-only")
	if !geminiAPIKeyAvailable() {
		t.Fatal("missing environment indicator")
	}
	var st chrome.ManagementState
	st.Provider = "google"
	for _, tc := range []struct {
		action, want string
		confirm      bool
	}{
		{"login", "login google", false}, {"logout", "logout google", true}, {"google-api-key", "login google --api-key", false}, {"google-disconnect", "logout google --disconnect", true}, {"gateway-key", "login vercel --api-key", false},
	} {
		args, confirm, err := managementCommand(tc.action, st)
		if strings.Join(args, " ") != tc.want || confirm != tc.confirm || err != nil {
			t.Errorf("%s: %q %t %v", tc.action, args, confirm, err)
		}
	}
}

func TestMissingWorkspaceProtectsDraft(t *testing.T) {
	for _, reason := range []string{"cancel", "reappeared", "reserved", "old-version", "already-open"} {
		t.Run(reason, func(t *testing.T) {
			home := testutil.IsolateHome(t)
			gone := filepath.Join(home, "gone")
			loop := &manualLoop{}
			coord := &Coordinator{fxPath: filepath.Join(home, "absent-fx"), fxVersion: "0.0.20"}
			old := newChatSession("", home, nil, nil)
			defer old.Close()
			s := &ProjectWindow{coord: coord, project: home, shell: chrome.DefaultShell(), loop: loop.dispatch, chat: old}
			s.chatUI.Draft = "unsent"
			s.chatUI.Attachments = []chrome.Attachment{{ID: 5, Name: "draft.png"}}
			if reason == "old-version" {
				coord.fxVersion = "0.0.19"
			}
			if reason == "already-open" {
				coord.sessions = []*ProjectWindow{{chat: &chatSession{sessionID: "fixture"}}}
			}
			asked := false
			s.confirmRecoverMissingDir = func(a, b, msg string) bool {
				asked = true
				if a != gone || b != home || !strings.Contains(msg, gone) || !strings.Contains(msg, "unsent draft") {
					t.Fatal("missing migration details")
				}
				switch reason {
				case "reappeared":
					if err := os.Mkdir(gone, 0700); err != nil {
						t.Fatal(err)
					}
				case "reserved":
					claim := leaseFor(t, &coord.sessionUse, "fixture")
					t.Cleanup(claim.release)
				}
				return reason != "cancel"
			}
			coord.sessionManagement(s).Resume("fixture", gone)
			loop.drain()
			if asked != (reason != "old-version" && reason != "already-open") || s.chat != old || s.chatUI.Draft != "unsent" || len(s.chatUI.Attachments) != 1 {
				t.Fatalf("asked=%v status=%q", asked, s.shell.History.ResumeProblem)
			}
		})
	}
}

func TestWorkspaceRecoveryOnlyForMissingDirectories(t *testing.T) {
	f := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(f, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if got, _ := classifyWorkspacePath(f); got != workspaceNotDirectory {
		t.Fatal(got)
	}
	for _, tc := range []struct {
		err  error
		want workspaceAccessState
	}{{os.ErrPermission, workspacePermissionDenied}, {os.ErrNotExist, workspaceOfflineVolume}, {os.ErrInvalid, workspaceUnavailable}} {
		got, _ := classifyWorkspacePathWithStat(filepath.FromSlash("/Volumes/offline/project"), func(string) (os.FileInfo, error) { return nil, tc.err }, "darwin")
		if filepath.Separator == '/' && got != tc.want {
			t.Errorf("access=%v want=%v", got, tc.want)
		}
	}
}

func TestFxThemeReadbackAndOverride(t *testing.T) {
	fx, ok := findRealFx020(t)
	if !ok {
		t.Skip("fx 0.0.20 unavailable")
	}
	home := testutil.IsolateHome(t)
	t.Setenv("FX_HOME", filepath.Join(home, "fxhome"))
	t.Setenv("FX_THEME", "")
	t.Setenv("FX_DISABLE_KEYCHAIN", "1")
	t.Setenv("FX_AUTO_UPGRADE", "0")
	ctx := context.Background()
	if _, err := fxcli.SetTheme(ctx, fx, home, "geist"); err != nil {
		t.Fatal(err)
	}
	if _, err := fxcli.SetTheme(ctx, fx, home, "invalid-fixture-12345"); err == nil {
		t.Error("accepted invalid theme")
	}
	snap := readThemeSnapshot(ctx, fx, home)
	if snap.err != nil || snap.list == nil || len(snap.list.Themes) == 0 || snap.show == nil || snap.show.Value != "geist" {
		t.Fatalf("readback %+v %v", snap.show, snap.err)
	}
	check, err := fxcli.ReadThemeCheck(ctx, fx, home, "geist")
	if err != nil || check == nil || check.Outcome == "" {
		t.Fatalf("check %+v %v", check, err)
	}
	t.Setenv("FX_THEME", "light")
	snap = readThemeSnapshot(ctx, fx, home)
	var state chrome.ManagementState
	applyThemeSnapshot(&state, snap)
	if snap.err != nil || state.ThemeVariable != "FX_THEME" || state.ThemeShown != "light" || state.ThemeRevision == 0 {
		t.Fatalf("override %+v %v", snap.show, snap.err)
	}
}

func TestRecentMentionsRemainBoundedPerProject(t *testing.T) {
	var r recentMentionStore
	project := t.TempDir()
	if r.record(project, "../outside") || r.record(project, project) {
		t.Fatal("path escaped project")
	}
	for i := 0; i < maxRecentMentionFiles+3; i++ {
		r.record(project, fmt.Sprintf("file-%d", i))
	}
	previous, epoch := r.snapshot(project)
	if len(previous) != maxRecentMentionFiles || !r.record(project, " a.go ") || r.record(project, " a.go ") {
		t.Fatal("wrong MRU bounds or deduplication")
	}
	now, next := r.snapshot(project)
	if now[0] != " a.go " || previous[0] != now[1] || next != epoch+1 {
		t.Fatal("filename or previous snapshot changed")
	}
	for i := range maxRecentMentionProjects {
		r.record(filepath.Join(project, fmt.Sprint(i)), "local.go")
	}
	if p, _ := r.snapshot(project); len(p) != 0 {
		t.Fatal("expired project still retained")
	}
}

func TestFxThemeCustomWarningsAndBrokenFiles(t *testing.T) {
	fx, ok := findRealFx020(t)
	if !ok {
		t.Skip("fx 0.0.20 unavailable")
	}
	home := testutil.IsolateHome(t)
	profile := filepath.Join(home, "fxhome")
	t.Setenv("FX_HOME", profile)
	t.Setenv("FX_THEME", "")
	t.Setenv("FX_DISABLE_KEYCHAIN", "1")
	t.Setenv("FX_AUTO_UPGRADE", "0")
	dir := filepath.Join(profile, "themes")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"trial": `{"unknownKey":"xyz"}`, "broken": "{"} {
		if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	check, err := fxcli.ReadThemeCheck(ctx, fx, home, "trial")
	if err != nil || check.Warnings != 1 || len(check.Problems) != 1 || !strings.Contains(check.Problems[0].Format(), "unknownKey") || strings.Contains(check.Problems[0].Format(), "{") {
		t.Fatalf("custom warning %+v %v", check, err)
	}
	if _, err := fxcli.SetTheme(ctx, fx, home, "trial"); err != nil {
		t.Fatal(err)
	}
	check, err = fxcli.ReadThemeCheck(ctx, fx, home, "broken")
	if err != nil || check.Errors != 1 || len(check.Problems) != 1 || !strings.Contains(check.Problems[0].Format(), "JSON") {
		t.Fatalf("broken theme report %+v %v", check, err)
	}
	if _, err := fxcli.SetTheme(ctx, fx, home, "broken"); err == nil {
		t.Fatal("saved invalid file")
	}
	snap := readThemeSnapshot(ctx, fx, home)
	if snap.err != nil || snap.show == nil || snap.show.Shown != "trial" || len(snap.show.Problems) != 1 || !strings.Contains(snap.show.Problems[0].Format(), "unknownKey") {
		t.Fatalf("readback %+v %v", snap.show, snap.err)
	}
}
