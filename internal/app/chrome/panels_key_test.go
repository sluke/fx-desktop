package chrome

import "testing"

func TestSidebarDynamicKeyStableForUnrelatedHostFields(t *testing.T) {
	base := Host{
		Active: "sess-1",
		Sessions: []SessionSummary{{
			ID: "sess-1", Title: "Audit", Status: AttentionWorking, Branch: "main",
		}},
		Data: SidebarData{ProjectPath: "/tmp/p", Workspace: WorkspaceRepo},
		Shell: func() *ShellState {
			sh := DefaultShell()
			return &sh
		}(),
	}
	key := sidebarDynamicKey(base)
	other := base
	other.Title = "Different title"
	other.Subtitle = "subtitle"
	other.StatusLeft = []string{"left"}
	other.StatusHi = "busy"
	other.Agent.Status = "Running"
	if got := sidebarDynamicKey(other); got != key {
		t.Fatalf("sidebar key changed for non-rail fields:\n%q\n%q", key, got)
	}
}