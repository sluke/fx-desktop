package chrome

import (
	"fmt"
	"testing"
)

func TestNextOpenConfigShowsPublishedOptionName(t *testing.T) {
	state := ConversationState{}
	h := ConversationHost{Ready: true, Configs: fixtureConfigs(), SetConfig: func(string, string) {}}
	ts, publish := testPublishedConversation(&state, &h, 1000, 760)
	ts.Frame()
	if err := ts.Click("glm-5.3-flash"); err != nil {
		t.Fatal(err)
	}
	if !ts.HasText("Model") || state.ConfigOpen != "model" {
		t.Fatal("fixture did not open the Model picker")
	}
	h.Configs = fixtureConfigs()
	h.Configs[1].Name = "Inference model"
	publish()
	if !ts.HasText("Inference model") || ts.HasText("Model") {
		t.Fatalf("open picker heading: old=%t, new=%t", ts.HasText("Model"), ts.HasText("Inference model"))
	}
}

func TestNextResizeUpdatesSplitWidthAndRestoresPreference(t *testing.T) {
	h, sh := testHost()
	sh.SidebarWidth = sidebarMaxWide
	sh.InspectorOpen = false
	ts, _ := testPublishedHost(&h, 1280, 800)
	left := func() float32 {
		ts.Frame()
		ts.Frame()
		main, ok := ts.Find("TERMINALVIEW")
		if !ok {
			t.Fatal("fixture main surface not found")
		}
		return main.X
	}
	wide := left()
	ts.Resize(720, 480)
	narrow := left()
	if narrow > wide-40 {
		t.Errorf("main left x wide=%.0f narrow=%.0f; sidebar did not visibly shrink", wide, narrow)
	}
	ts.Resize(1280, 800)
	restored := left()
	if sh.SidebarWidth != sidebarMaxWide || restored != wide {
		t.Errorf("restored main x=%.0f (want %.0f), preferred sidebar width=%g (want %d)", restored, wide, sh.SidebarWidth, sidebarMaxWide)
	}
}

var nextConfigKey string

func BenchmarkNextClosedConfigKey(b *testing.B) {
	for _, choices := range []int{0, 40, 200, 800} {
		b.Run(fmt.Sprint(choices), func(b *testing.B) {
			model := fixtureConfigs()[1]
			model.Options = make([]ConfigChoice, 0, choices)
			for i := 0; i < choices; i++ {
				id := fmt.Sprintf("gateway/provider/model-%04d", i)
				model.Options = append(model.Options, ConfigChoice{Value: id, Name: id})
			}
			h := ConversationHost{Ready: true, Configs: []ConfigOption{model}}
			state := ConversationState{}
			b.ReportAllocs()
			for b.Loop() {
				nextConfigKey = configPanelDynamicKey(h, &state)
			}
		})
	}
}
