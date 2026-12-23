package chrome

import (
	"testing"
)

func TestFileRailTracksSessionContext(t *testing.T) {
	h, _ := testHost()
	h.Conversation = true
	h.Files.Root = h.Data.ProjectPath
	for i := 0; i < 80; i++ {
		name := "file-" + itoa(i)
		h.Files.Rows = append(h.Files.Rows, FileRow{Name: name, Path: name, Abs: "/p/proj/" + name})
	}
	ts, publish := testPublishedHost(&h, float32(1280), float32(800))
	for _, used := range []int{100, 800} {
		h.Agent.ContextUsed, h.Agent.ContextTotal = used, 1000
		publish()
		mustHave(t, ts, "Context", countText(used)+" / 1.0k")
		list, ok := ts.Find("Workspace files")
		footer, found := ts.Find("Context")
		if !ok || !found || list.H <= 0 || list.Y+list.H > footer.Y || footer.Y < 600 {
			t.Fatalf("file list and footer bounds: %+v %+v", list, footer)
		}
		mustNotHave(t, ts, "fx telemetry", "Runtime", "Open windows")
	}
	h.Agent.ContextTotal = 0
	h.Agent.Tokens = "4.5M"
	publish()
	mustHave(t, ts, "Session", "4.5M")
	mustNotHave(t, ts, "Context", "Context usage unavailable", "800 / 1.0k")
	h.Agent.Tokens = ""
	publish()
	mustHave(t, ts, "Session", "—")
	mustNotHave(t, ts, "4.5M")
}
