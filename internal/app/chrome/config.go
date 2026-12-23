package chrome

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"fx-desktop/internal/conversation"
)

// The session configuration model is the conversation package's.
type ConfigOption = conversation.ConfigOption
type ConfigChoice = conversation.ConfigChoice
type ModeOption = conversation.ModeOption

// configLabel never renders an empty control: fx names its options, but an
// unnamed one has to stay usable.
func configLabel(o ConfigOption) string {
	if strings.TrimSpace(o.Name) != "" {
		return o.Name
	}
	return o.ID
}

// choiceLabel is the display text for a value. A value fx did not list (it
// changed underneath us) shows as itself rather than as blank.
func choiceLabel(o ConfigOption, value string) string {
	for _, ch := range o.Options {
		if ch.Value == value {
			if strings.TrimSpace(ch.Name) != "" {
				return ch.Name
			}
			return ch.Value
		}
	}
	return value
}

// shortChoice keeps a value readable in the strip: fx names models by a long
// path, and the tail is the part that identifies the model.
func shortChoice(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '/'); i >= 0 && i+1 < len(s) {
		return s[i+1:]
	}
	return s
}

// findConfig returns the option with this id.
func findConfig(options []ConfigOption, id string) (ConfigOption, bool) {
	return conversation.FindConfig(options, id)
}

// ModeConfig is the option fx uses for the ACP mode: the one whose category
// says so. Matching the category first keeps a renamed id working, and both
// the settings overview and the app resolve the same published option.
func ModeConfig(options []ConfigOption) (ConfigOption, bool) {
	return conversation.ModeConfig(options)
}

func permissionButtonLabel(mode ConfigOption) string {
	if mode.CurrentValue == "" {
		return "Permission"
	}
	return choiceLabel(mode, mode.CurrentValue)
}

// selectableConfigs are the options that become a strip button. The mode is
// excluded from the compact strip; it remains in the complete settings overview.
func selectableConfigs(options []ConfigOption) []ConfigOption {
	out := make([]ConfigOption, 0, len(options))
	for _, o := range options {
		if o.Category == "mode" || o.ID == "mode" {
			continue
		}
		out = append(out, o)
	}
	return out
}

func (state *ConversationState) refreshConfig() {
	if state.configRevision != nil {
		state.configRevision.Update(func(revision uint64) uint64 { return revision + 1 })
	}
}

// toggleConfig opens one option's picker, or closes it when it is already
// open, so a strip button is a real toggle rather than a panel that has to be
// dismissed somewhere else.
func toggleConfig(state *ConversationState, id string) {
	defer state.refreshConfig()
	state.AdvancedOpen = false
	state.ConfigListOpen = false
	if state.ConfigOpen == id {
		state.ConfigOpen = ""
		return
	}
	state.ConfigOpen = id
	state.ConfigQuery = ""
}

// closeConfig dismisses the open picker.
func closeConfig(state *ConversationState) {
	defer state.refreshConfig()
	state.AdvancedOpen = false
	state.ConfigListOpen = false
	state.ConfigOpen = ""
	state.ConfigQuery = ""
}

// configPanelDynamicKey fingerprints the configuration overlays. Unrelated
// transcript publishes leave it unchanged so pickers keep focus.
func configPanelDynamicKey(h ConversationHost, state *ConversationState) string {
	if state == nil || (!state.AdvancedOpen && !state.ConfigListOpen && state.ConfigOpen == "") {
		return "closed"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "adv=%t\x1elist=%t\x1eopen=%s\x1e",
		state.AdvancedOpen, state.ConfigListOpen, state.ConfigOpen)
	if state.AdvancedOpen {
		fmt.Fprintf(&b, "ready=%t\x1ecfgchg=%t\x1eadvprob=%s\x1eeff=%s\x1efast=%t\x1eultra=%t\x1esetadv=%t",
			h.Ready, h.ConfigChanging, h.AdvancedProblem, h.Effort, h.Fast, h.Ultra, h.SetAdvanced != nil)
		return b.String()
	}
	options := h.Configs
	if !state.ConfigListOpen {
		if option, ok := findConfig(h.Configs, state.ConfigOpen); ok {
			options = []ConfigOption{option}
		}
	}
	for _, o := range options {
		fmt.Fprintf(&b, "%s\x1e%s\x1e%s\x1e%d\x1f", o.ID, o.Name, o.CurrentValue, len(o.Options))
		for _, choice := range o.Options {
			fmt.Fprintf(&b, "%s\x1e%s\x1f", choice.Value, choice.Name)
		}
	}
	fmt.Fprintf(&b, "ready=%t\x1ecfgchg=%t", h.Ready, h.ConfigChanging)
	return b.String()
}

// configPanelFingerprint is the zero-allocation fingerprint used by DynamicOn
// for configuration overlays, covering the same fields as configPanelDynamicKey.
func configPanelFingerprint(h ConversationHost, state *ConversationState) uint64 {
	if state == nil || (!state.AdvancedOpen && !state.ConfigListOpen && state.ConfigOpen == "") {
		return 0
	}
	hash := fnvInit()
	hash = fnvBool(hash, state.AdvancedOpen)
	hash = fnvBool(hash, state.ConfigListOpen)
	hash = fnvStr(hash, state.ConfigOpen)
	if state.AdvancedOpen {
		hash = fnvBool(hash, h.Ready)
		hash = fnvBool(hash, h.ConfigChanging)
		hash = fnvStr(hash, h.AdvancedProblem)
		hash = fnvStr(hash, h.Effort)
		hash = fnvBool(hash, h.Fast)
		hash = fnvBool(hash, h.Ultra)
		hash = fnvBool(hash, h.SetAdvanced != nil)
		return hash
	}
	if !state.ConfigListOpen {
		if option, ok := findConfig(h.Configs, state.ConfigOpen); ok {
			hash = fnvConfigOption(hash, option)
		} else {
			for _, o := range h.Configs {
				hash = fnvConfigOption(hash, o)
			}
		}
	} else {
		for _, o := range h.Configs {
			hash = fnvConfigOption(hash, o)
		}
	}
	hash = fnvBool(hash, h.Ready)
	hash = fnvBool(hash, h.ConfigChanging)
	return hash
}

func fnvConfigOption(hash uint64, o ConfigOption) uint64 {
	hash = fnvStr(hash, o.ID)
	hash = fnvStr(hash, o.Name)
	hash = fnvStr(hash, o.CurrentValue)
	hash = fnvInt(hash, len(o.Options))
	for _, choice := range o.Options {
		hash = fnvStr(hash, choice.Value)
		hash = fnvStr(hash, choice.Name)
	}
	return hash
}

func configOpenKey(state *ConversationState) string {
	switch {
	case state.AdvancedOpen:
		return "advanced"
	case state.ConfigListOpen:
		return "list"
	case state.ConfigOpen != "":
		return "open\x1e" + state.ConfigOpen
	default:
		return "closed"
	}
}

// The strip's geometry, named because the composer decides what fits on its
// row from the same arithmetic the strip lays out with: a button carries its
// label at configLabelSize with configButtonPad on each side, a fixed folder
// button switches the workspace, and one gutter joins whatever
// the strip shows.
const (
	configLabelSize      = 11
	configStripGap       = 4
	configButtonPad      = 7
	workspaceButtonWidth = 28
)

func configButtonLabel(o ConfigOption) string {
	value := shortChoice(choiceLabel(o, o.CurrentValue))
	if value == "" {
		return configLabel(o)
	}
	if o.ID == "provider" || o.ID == "model" || o.ID == "effort" || strings.EqualFold(o.Name, "Reasoning Effort") {
		return value
	}
	return configLabel(o) + " · " + value
}

// configStripLabels is the label each option's button carries, in fx's order.
// The composer measures them before the strip is built: an option is shown
// whole or left out, and which one it is cannot depend on a layout pass that
// has not run yet.
func configStripLabels(options []ConfigOption) []string {
	opts := selectableConfigs(options)
	out := make([]string, 0, len(opts))
	for _, o := range opts {
		out = append(out, configButtonLabel(o))
	}
	return out
}

// configButtonWidth is the room one option's button asks for.
func configButtonWidth(label string) float32 {

	text := ui.ShapeText(label, style.Of(style.Font(MonoFont), style.FontSize(configLabelSize)), 0).Width
	return text + 2*configButtonPad
}

// configStrip is the session's live configuration under the composer: the
// workspace switch first, followed by non-mode fx options, up to shown of them — the composer measures how many
// fit and passes the count in. ClipX is the fence behind that arithmetic: a
// button the strip did not count is cut at its own edge rather than drawn
// across the send arrow beside it.
func configStrip(state *ConversationState, h ConversationHost, p Palette, shown int) {
	if len(h.Configs) == 0 && h.SwitchWorkspace == nil {
		return
	}

	ui.Row().Style(style.Overflow(style.ClipX), style.Align(style.Center), style.Gap(configStripGap)).Label("Composer options").Children(func() {
		if h.SwitchWorkspace != nil {

			ui.Button("").Label("Switch workspace").Tooltip("Switch workspace (⌘O)").
				Style(style.Width(workspaceButtonWidth), style.Height(workspaceButtonWidth), style.Padding(Space0), style.NoShrink(true), style.Radius(controlRadius), style.BorderWidth(0), style.Background(p.Surface)).OnClick(h.SwitchWorkspace).
				Children(func() {

					ui.Icon(IconExplorer).Style(style.FontSize(IconLarge), style.TextColor(p.InkMuted))
				})
		}

		if mode, ok := ModeConfig(h.Configs); ok {

			button := ui.Button(permissionButtonLabel(mode)).Tooltip("Change permission mode").
				Style(style.FontSize(configLabelSize), style.Padding(Space2, configButtonPad), style.Radius(controlRadius), style.BorderWidth(0), style.Background(p.Surface), style.TextColor(p.InkMuted)).
				Disabled(!h.Ready || h.ConfigChanging || len(mode.Options) == 0).
				OnClick(func() { toggleConfig(state, mode.ID) })

			stateSurface(button, p, state.ConfigOpen == mode.ID)
		}

		for i, option := range selectableConfigs(h.Configs) {
			if i >= shown {
				break
			}
			option := option
			open := state.ConfigOpen == option.ID
			value := choiceLabel(option, option.CurrentValue)
			label := configButtonLabel(option)
			button := ui.Button(label).Style(style.FontSize(configLabelSize), style.BorderWidth(0), style.Padding(Space2, configButtonPad), style.Radius(controlRadius)).
				Tooltip(fmt.Sprintf("%s: %s", configLabel(option), value)).
				Disabled(!h.Ready || h.ConfigChanging || h.Busy).
				OnClick(func() { toggleConfig(state, option.ID) })
			if open {

				button.Style(style.Background(p.Sunken)).Style(style.TextColor(p.InkStrong))
			} else {

				button.Style(style.Background(p.Surface)).Style(style.TextColor(p.InkMuted))
			}
		}
	})
}

// configOverview preserves access to every option when the compact strip
// yields its buttons. Values remain the authoritative snapshot from fx.
func configOverview(state *ConversationState, host func() ConversationHost, p Palette) {
	h := host()
	if len(h.Configs) == 0 {
		return
	}

	ui.Column().Style(style.Width(style.Fill), style.MaxHeight(260), style.Radius(RadiusControl), style.Background(p.Surface), style.BorderWidth(1), style.BorderColor(p.Hairline), style.Overflow(style.Clip)).Label("All session settings panel").Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Padding(Space4, Space5), style.Align(style.Center)).Children(func() {
			strongText("Session settings", p.InkStrong)
			ui.Box().Style(style.Grow(1))

			ui.Button("Close").Style(style.FontSize(TypeLabel), style.BorderWidth(0), style.Background(p.Surface)).OnClick(func() { closeConfig(state) })
		})
		ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(210)).Children(func() {
			for _, option := range h.Configs {
				option := option

				ui.ButtonBase().Key(option.ID).Style(style.Width(style.Fill), style.Padding(Space4, Space5), style.Gap(Space4), style.Align(style.Center)).
					Label("Configure " + configLabel(option)).Disabled(!h.Ready || h.ConfigChanging || len(option.Options) == 0).
					OnClick(func() { toggleConfig(state, option.ID) }).Children(func() {

					ui.Text(configLabel(option)).Style(style.FontSize(TypeInput), style.TextColor(p.Ink), style.NoShrink(true))
					ui.Box().Style(style.Grow(1))

					ui.Text(shortChoice(choiceLabel(option, option.CurrentValue))).Style(style.FontSize(TypeControl), style.TextColor(p.InkMuted), style.SingleLine(true), style.MinWidth(0))

					ui.Icon(IconChevron).Style(style.FontSize(IconSmall), style.TextColor(p.InkMuted))
				})
			}
			ui.ButtonBase().Style(style.Width(style.Fill), style.Padding(Space4, Space5), style.Gap(Space4), style.Align(style.Center)).
				Label("Reasoning and speed").Disabled(!h.Ready || h.ConfigChanging || h.SetAdvanced == nil).
				OnClick(func() {
					latest := host()
					state.ConfigListOpen = false
					state.ConfigOpen = ""
					state.AdvancedOpen = true
					if latest.Effort == "" {
						state.AdvancedEffort = "auto"
					} else {
						state.AdvancedEffort = latest.Effort
					}
					state.AdvancedFast, state.AdvancedUltra = latest.Fast, latest.Ultra
					state.refreshConfig()
				}).Children(func() {

				ui.Text("Reasoning and speed").Style(style.FontSize(TypeInput), style.TextColor(p.Ink), style.NoShrink(true))
				ui.Box().Style(style.Grow(1))

				ui.Icon(IconChevron).Style(style.FontSize(IconSmall), style.TextColor(p.InkMuted))
			})
		})
	})
}

// advancedSettings edits the model-dependent settings fx accepts through
// session/set_config_option but does not publish in session/new. They are
// deliberately kept out of the ordinary option list: a model that rejects
// one should show a setting error, not look like a broken conversation.
func advancedSettings(state *ConversationState, h ConversationHost, p Palette) {

	ui.Column().Style(style.Width(style.Fill), style.MaxHeight(340), style.Radius(RadiusControl), style.Background(p.Surface), style.BorderWidth(1), style.BorderColor(p.Hairline), style.Overflow(style.Clip)).Label("Reasoning and speed panel").Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Padding(Space4, Space5), style.Align(style.Center)).Children(func() {
			strongText("Reasoning and speed", p.InkStrong)
			ui.Box().Style(style.Grow(1))

			ui.Button("Close").Style(style.FontSize(TypeLabel), style.BorderWidth(0), style.Background(p.Surface), style.TextColor(p.InkMuted)).
				OnClick(func() { state.AdvancedOpen = false; state.refreshConfig(); state.Input.Focus() })
		})
		ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(245)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(Space1, Space5, Space5, Space5), style.Gap(Space4)).Children(func() {
				// A model that rejects one of these reports its own error
				// below; the panel does not need to predict it in prose.

				mono(ui.Text("Reasoning effort")).Style(style.FontSize(TypeBadge), style.TextColor(p.InkMuted))
				ui.RadioGroup(func() {
					choiceAdvancedEffort := bindFormValue(&state.AdvancedEffort)
					for _, level := range []string{"auto", "minimal", "low", "medium", "high", "xhigh"} {

						ui.Radio(choiceAdvancedEffort, level, level).Style(style.FontSize(TypeControl))
					}
				})
				ui.Column().Style(style.Width(style.Fill), style.Gap(Space1)).Children(func() {

					ui.Checkbox(bindFormValue(&state.AdvancedFast), "Fast mode").Style(style.FontSize(TypeControl))

					ui.Checkbox(bindFormValue(&state.AdvancedUltra), "Ultra mode").Style(style.FontSize(TypeControl))
				})
				if h.AdvancedProblem != "" {

					ui.Text(h.AdvancedProblem).Style(style.FontSize(TypeLabel), style.TextColor(p.Danger)).Selectable()
				}
			})
		})

		ui.Row().Style(style.Width(style.Fill), style.Padding(Space4, Space5, Space5, Space5), style.Gap(Space4), style.Justify(style.End), style.BorderColor(p.Hairline), style.BorderWidth(1, 0, 0, 0)).Children(func() {
			ui.Button("Apply").Style(style.FontSize(TypeControl), style.Padding(ButtonPadY, ButtonPadX)).Disabled(!h.Ready || h.ConfigChanging || h.SetAdvanced == nil).
				OnClick(func() {
					if h.SetAdvanced == nil {
						return
					}
					h.SetAdvanced(state.AdvancedEffort, state.AdvancedFast, state.AdvancedUltra)
					state.AdvancedOpen = false
					state.refreshConfig()
					state.Input.Focus()
				})
		})
	})
}

// configDropdown is the picker for one config option. It opens directly above
// the composer instead of as a window-level sheet: it belongs to this
// conversation, and a long model list scrolls inside it.
func configDropdown(state *ConversationState, host func() ConversationHost, p Palette) {
	if _, ok := findConfig(host().Configs, state.ConfigOpen); !ok {
		return
	}

	ui.Column().Style(style.Width(style.Fill), style.MaxHeight(260), style.Radius(RadiusControl), style.Background(p.Surface), style.BorderWidth(1), style.BorderColor(p.Hairline), style.Overflow(style.Clip)).
		Children(func() {
			ui.DynamicOn(func() string {
				option, ok := findConfig(host().Configs, state.ConfigOpen)
				if !ok {
					return ""
				}
				return configLabel(option)
			}, func(label string) {
				if label == "" {
					return
				}
				ui.Row().Style(style.Width(style.Fill), style.Padding(Space4, Space5), style.Align(style.Center), style.Gap(Space4)).Children(func() {

					mono(ui.Text(label)).Style(style.FontSize(TypeLabel), style.FontWeight(500), style.TextColor(p.InkStrong), style.SingleLine(true))
					ui.Box().Style(style.Grow(1))

					ui.Button("Close").Style(style.FontSize(TypeLabel), style.BorderWidth(0), style.Background(p.Surface), style.TextColor(p.InkMuted)).
						OnClick(func() { closeConfig(state) })
				})
			})
			// A filter only earns its space when the list is long enough to
			// need one; three permission modes do not. It stays mounted while
			// the heading and the choices publish.

			query := bindFormValue(&state.ConfigQuery)
			ui.Show(func() bool {
				option, ok := findConfig(host().Configs, state.ConfigOpen)
				return ok && len(option.Options) > 8
			}, func() {
				ui.Row().Style(style.Width(style.Fill), style.Padding(Space0, Space5, Space3, Space5)).Children(func() {

					ui.TextInput(query).Placeholder("Filter…").Style(style.FontSize(TypeInput), style.BorderWidth(0), style.Background(p.Surface), style.Width(style.Fill))
				})
			})
			type configDropdownKey struct {
				fp    uint64
				query string
			}
			ui.DynamicOn(func() configDropdownKey {
				h := host()
				if _, ok := findConfig(h.Configs, state.ConfigOpen); !ok {
					return configDropdownKey{query: query.Get()}
				}
				return configDropdownKey{fp: configPanelFingerprint(h, state), query: query.Get()}
			}, func(configDropdownKey) {
				option, ok := findConfig(host().Configs, state.ConfigOpen)
				if !ok {
					return
				}
				h := host()
				q := strings.ToLower(strings.TrimSpace(query.Peek()))
				optLabel := configLabel(option)
				type dropdownChoice struct {
					idx    int
					choice ConfigChoice
					text   string
				}
				matched := make([]dropdownChoice, 0, len(option.Options))
				for i, choice := range option.Options {
					text := choice.Value
					if strings.TrimSpace(choice.Name) != "" {
						text = choice.Name
					}
					if q != "" && !strings.Contains(strings.ToLower(text), q) && !strings.Contains(strings.ToLower(choice.Value), q) {
						continue
					}
					matched = append(matched, dropdownChoice{idx: i, choice: choice, text: text})
				}
				if len(matched) == 0 {
					ui.Text("No matching value").Style(style.FontSize(TypeInput), style.TextColor(p.InkMuted), style.Padding(Space6, Space5))
					return
				}
				disabled := !h.Ready || h.ConfigChanging || h.SetConfig == nil
				ui.List(func() []dropdownChoice { return matched }, func(dc dropdownChoice) int { return dc.idx }, func(dc dropdownChoice, _ ui.ListRow) {
					choice := dc.choice
					text := dc.text
					active := choice.Value == option.CurrentValue
					ui.ButtonBase().Label(fmt.Sprintf("Select %s: %s", optLabel, text)).
						Style(style.Width(style.Fill), style.Padding(Space3, Space5), style.Align(style.Center), style.Gap(Space4)).
						Disabled(disabled).
						OnClick(func() {
							closeConfig(state)
							latest := host()
							if !active && latest.SetConfig != nil {
								latest.SetConfig(option.ID, choice.Value)
							}
						}).
						Children(func() {
							ui.Text(text).Style(style.FontSize(TypeInput), style.TextColor(p.Ink), style.SingleLine(true))
							if choice.Name != choice.Value && choice.Name != "" {
								ui.Text(choice.Value).Style(style.FontSize(TypeLabel), style.TextColor(p.InkMuted), style.SingleLine(true))
							}
							ui.Box().Style(style.Grow(1))
							if active {
								mono(ui.Text("current")).Style(style.FontSize(TypeBadge), style.TextColor(p.Accent))
							}
						})
				}).Style(style.Width(style.Fill), style.MaxHeight(200)).Label(optLabel + " options")
			})
		})
}
