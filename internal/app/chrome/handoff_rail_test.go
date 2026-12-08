package chrome

import "testing"

func TestHandoffSavedWorkspaceRoutesToLatestSnapshot(t *testing.T) {
	h, _ := testHost()
	h.Data.Saved[0].Workspace = "/p/old"
	var gotID, gotWorkspace string
	h.Actions.ResumeSession = func(id, workspace string) {
		gotID, gotWorkspace = id, workspace
	}
	ts, publish := testPublishedHost(&h, 1280, 800)
	ts.Frame()
	h.Data.Saved = append([]SavedSession(nil), h.Data.Saved...)
	h.Data.Saved[0].Workspace = "/p/new"
	publish()
	ts.Frame()
	if err := ts.Click("Rename the panel"); err != nil {
		t.Fatal(err)
	}
	if gotID != "abc123" || gotWorkspace != "/p/new" {
		t.Fatalf("resume got (%q, %q), want (abc123, /p/new)", gotID, gotWorkspace)
	}
}