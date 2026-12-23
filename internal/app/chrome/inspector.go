package chrome

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func inspectorPanel(host func() Host, sh *ShellState, p Palette) {
	size := ui.Current().Size()

	ui.Column().Style(s.NoShrink(true), s.Width(func() float32 {
		return inspectorWidth(size.Get().Width, host(), sh)
	}), s.Height(s.Fill), s.Background(p.Surface), s.BorderColor(p.Hairline), s.BorderWidth(0, 1, 0, 0)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0)).Children(func() {
			ui.Show(func() bool { return host().Data.ProjectPath != "" }, func() {
				fileBrowserPanel(host, p)
			})
		})
		ui.DynamicOn(func() agentContextKey { return agentContextDynamicKey(host().Agent) }, func(agentContextKey) {
			contextSection(host(), p)
		})
	})
}

func contextSection(h Host, p Palette) {
	a := h.Agent
	sessionTokens := a.Tokens
	if sessionTokens == "" {
		sessionTokens = "—"
	}

	ui.Column().Style(s.NoShrink(true), s.Width(s.Fill), s.Padding(Space4, panelPad), s.Gap(Space3), s.BorderColor(p.Hairline), s.BorderWidth(1, 0, 0, 0)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center)).Children(func() {

			mono(ui.Text("Context & Memory")).Style(s.FontSize(TypeLabel), s.TextColor(p.InkStrong))
			ui.Box().Style(s.Grow(1), s.MinWidth(0))
			if a.ContextTotal > 0 {
				sat := float64(a.ContextUsed) / float64(a.ContextTotal) * 100
				col := p.Accent
				if sat >= 80 {
					col = p.Warn
				}

				mono(ui.Text(satText(sat))).Style(s.FontSize(TypeBadge), s.TextColor(col))
			}
		})
		if a.ContextTotal > 0 {
			segmentedMeter(p, a.ContextUsed, a.ContextTotal, 28)

			mono(ui.Text(countText(a.ContextUsed)+" / "+countText(a.ContextTotal)+" tokens")).Style(s.FontSize(TypeLabel), s.TextColor(p.InkMuted))
		} else {

			mono(ui.Text("Context usage unavailable")).Style(s.FontSize(TypeLabel), s.TextColor(p.InkMuted))
		}
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center)).Children(func() {

			mono(ui.Text("Session tokens")).Style(s.FontSize(TypeLabel), s.TextColor(p.InkMuted))
			ui.Box().Style(s.Grow(1), s.MinWidth(0))

			mono(ui.Text(sessionTokens)).Style(s.FontSize(TypeLabel), s.TextColor(p.InkStrong))
		})
	})
}

// satText prints context saturation without pretending to more precision
// than the two counts carry.
func satText(sat float64) string {
	if sat < 10 {
		return itoa(int(sat)) + "%"
	}
	whole := int(sat)
	frac := int((sat - float64(whole)) * 10)
	return itoa(whole) + "." + itoa(frac) + "%"
}
