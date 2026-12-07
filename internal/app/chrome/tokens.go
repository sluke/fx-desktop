package chrome

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"fx-desktop/internal/prefs"
)

// A quiet macOS shell: one sidebar, an open work surface, and compact metadata.
const (
	TitleBarHeight     = 52
	titleBarHeight     = TitleBarHeight
	sidebarDefaultWide = 248
	// ui.Split only guarantees a ~10 DIP pane on either side of its divider.
	// Keep the app's sidebar useful and leave the conversation at least
	// mainMinWide; without this a drag can collapse either pane.
	sidebarMinWide   = 200
	sidebarMaxWide   = 360
	mainMinWide      = 420
	sessionBarHeight = 32
	statusBarHeight  = 24
	agentBarHeight   = 32
	terminalInset    = 12
	sheetRadius      = RadiusSheet
	sheetBorderWidth = 1
	contentMaxWidth  = 560
	controlRadius    = RadiusControl
	panelPad         = Space7

	// iconRailWide is the vertical navigation rail inside the sidebar. It
	// is part of the sidebar, so the splitter seam stays exactly at
	// SidebarWidth and the conversation keeps the width it always had.
	iconRailWide = 44
	// inspectorWide is the right-hand telemetry panel. It appears only when
	// the window can afford it beside a usable conversation.
	inspectorWide = 284
)

// Font families follow the design's dual-family architecture. JetBrains Mono
// is the workhorse and, inside a surface, the only family: the window title,
// sheet titles, panel headers, buttons, labels, readouts and code all share
// it, so a panel never changes face halfway down. Geist is reserved for the
// start screens' display headings — the large wordmark and page title — the
// one place the design's headline scale is used. The families after each
// Latin face keep Han text on the same spec: a proportional CJK companion
// for Geist, a monospaced CJK companion for JetBrains Mono. MyGo takes the
// first family with a glyph, so each script stays in its lane.
const (
	SansFont = "Geist, PingFang SC, Noto Sans CJK SC"
	MonoFont = "JetBrains Mono, Noto Sans Mono CJK SC, PingFang SC"
)

// Palette separates navigation from the working surface and gives feedback
// consistent signal colors. InkMuted is for secondary text and InkFaint is
// for decoration.
type Palette struct {
	Window      s.Color // bedrock: window background
	Surface     s.Color // raised rails, panels, cards
	SurfaceHi   s.Color // hovered or pressed rows, bubbles
	Sunken      s.Color // meter wells, input fields
	Ink         s.Color // primary text and strong strokes
	InkStrong   s.Color // titles, terminal-adjacent emphasis
	InkMuted    s.Color // secondary text (AA on all surfaces)
	InkFaint    s.Color // decor only: ghost glyphs, never text
	Hairline    s.Color // 1px grouping rules
	Edge        s.Color // control borders, >= 3:1
	Accent      s.Color // active marks and meters
	AccentHover s.Color // pressed/hover accent fills
	AccentSoft  s.Color // tinted wells behind accent content
	AccentOnBar s.Color // emphasis text on the status bar fill
	OnAccent    s.Color // text on an Accent fill
	OK          s.Color // added files, done steps
	Danger      s.Color // deleted files, failed states
	// Warn is the attention tone: a session blocked on the user is neither
	// a success nor a failure, and reusing Accent made an approval look
	// like ordinary emphasis. It is also used as text, so it carries the
	// same >= 4.5 contrast as the ink tones.
	Warn     s.Color
	Purple   s.Color // model/provider signatures
	TermBG   s.Color // terminal card
	TermText s.Color // terminal foreground
	TermDim  s.Color // terminal secondary text (AA on TermBG)
	OnInk    s.Color // text on Ink and Accent fills
	// Scrim and SheetShadow are the modal layer, not the workbench: they
	// dim the window behind a sheet without turning a light theme muddy.
	Scrim       s.Color
	SheetShadow s.Color
}

// Emerald draws its surfaces from the icon's blue and teal background, its
// active marks from the jade wing, and its attention color from the gold tail.
var emeraldPalette = Palette{
	Window:      s.Hex("#0C2029"),
	Surface:     s.Hex("#122C35"),
	SurfaceHi:   s.Hex("#1B3D45"),
	Sunken:      s.Hex("#0A1921"),
	Ink:         s.Hex("#D8EDEB"),
	InkStrong:   s.Hex("#F1F8ED"),
	InkMuted:    s.Hex("#A1BCBD"),
	InkFaint:    s.Hex("#698A8F"),
	Hairline:    s.Hex("#27464E"),
	Edge:        s.Hex("#63888C"),
	Accent:      s.Hex("#68DDC0"),
	AccentHover: s.Hex("#92E8D3"),
	AccentSoft:  s.Hex("#123A37"),
	AccentOnBar: s.Hex("#A1BCBD"),
	OnAccent:    s.Hex("#0A1921"),
	OK:          s.Hex("#B0E488"),
	Danger:      s.Hex("#FFA19B"),
	Warn:        s.Hex("#F1D28B"),
	Purple:      s.Hex("#C8B7EF"),
	TermBG:      s.Hex("#0C2029"),
	TermText:    s.Hex("#D8EDEB"),
	TermDim:     s.Hex("#A1BCBD"),
	OnInk:       s.Hex("#0A1921"),
	Scrim:       s.RGBA(4, 13, 18, 0.62),
	SheetShadow: s.RGBA(4, 13, 18, 0.50),
}

func palette(t *ui.Theme) Palette {
	// MyGo retains the light/dark scheme bit for native widgets. The applied
	// window color identifies the custom palette even in local theme copies.
	if t.Dark && t.Background == emeraldPalette.Window {
		return emeraldPalette
	}
	if t.Dark {
		return Palette{
			Window:      s.Hex("#090909"),
			Surface:     s.Hex("#121214"),
			SurfaceHi:   s.Hex("#18181B"),
			Sunken:      s.Hex("#0E0E10"),
			Ink:         s.Hex("#E5E1E4"),
			InkStrong:   s.Hex("#FFFFFF"),
			InkMuted:    s.Hex("#A1A1AA"),
			InkFaint:    s.Hex("#52525B"),
			Hairline:    s.Hex("#272727"),
			Edge:        s.Hex("#797979"),
			Accent:      s.Hex("#00F5FF"),
			AccentHover: s.Hex("#63F7FF"),
			AccentSoft:  s.Hex("#0E2A2D"),
			AccentOnBar: s.Hex("#A1A1AA"),
			OnAccent:    s.Hex("#09090B"),
			OK:          s.Hex("#34D399"),
			Danger:      s.Hex("#F87171"),
			Warn:        s.Hex("#FBBF24"),
			Purple:      s.Hex("#C084FC"),
			TermBG:      s.Hex("#090909"),
			TermText:    s.Hex("#E5E1E4"),
			TermDim:     s.Hex("#A1A1AA"),
			OnInk:       s.Hex("#09090B"),
			Scrim:       s.RGBA(0, 0, 0, 0.55),
			SheetShadow: s.RGBA(0, 0, 0, 0.45),
		}
	}
	return Palette{
		Window:      s.Hex("#FFFFFF"),
		Surface:     s.Hex("#F5F5F5"),
		SurfaceHi:   s.Hex("#E8E8E8"),
		Sunken:      s.Hex("#EBEBEB"),
		Ink:         s.Hex("#242424"),
		InkStrong:   s.Hex("#111113"),
		InkMuted:    s.Hex("#5F5F66"),
		InkFaint:    s.Hex("#8A8A92"),
		Hairline:    s.Hex("#E4E4E4"),
		Edge:        s.Hex("#858585"),
		Accent:      s.Hex("#0E7490"),
		AccentHover: s.Hex("#155E75"),
		AccentSoft:  s.Hex("#E0F7FA"),
		AccentOnBar: s.Hex("#5F5F66"),
		OnAccent:    s.Hex("#FFFFFF"),
		OK:          s.Hex("#047857"),
		Danger:      s.Hex("#B91C1C"),
		Warn:        s.Hex("#8A5A00"),
		Purple:      s.Hex("#7E22CE"),
		TermBG:      s.Hex("#FFFFFF"),
		TermText:    s.Hex("#242424"),
		TermDim:     s.Hex("#5F5F66"),
		OnInk:       s.Hex("#FFFFFF"),
		// A 55% black veil is right on near-black, but on paper it reads as
		// disabled chrome. Lift the veil and soften the cast shadow instead.
		Scrim:       s.RGBA(0, 0, 0, 0.22),
		SheetShadow: s.RGBA(0, 0, 0, 0.16),
	}
}

// Color accessors for hosts outside the package that need brand tones
// (the picker page headline, for example) without exposing Palette itself.
func AccentColor() s.Color    { c := ui.Current(); return palette(c.Theme()).Accent }
func InkStrongColor() s.Color { c := ui.Current(); return palette(c.Theme()).InkStrong }
func InkMutedColor() s.Color  { c := ui.Current(); return palette(c.Theme()).InkMuted }
func InkColor() s.Color       { c := ui.Current(); return palette(c.Theme()).Ink }
func SurfaceColor() s.Color   { c := ui.Current(); return palette(c.Theme()).Surface }
func EdgeColor() s.Color      { c := ui.Current(); return palette(c.Theme()).Edge }
func HairlineColor() s.Color  { c := ui.Current(); return palette(c.Theme()).Hairline }

// mono applies the terminal face to a run of text. Every readout, path,
// badge and key hint in the shell uses it; prose stays in Geist.
func mono(e ui.Element) ui.Element {
	return e.Style(s.Font(MonoFont))
}

// labelText is the shell's structural caption: compact, monospaced, and
// spaced the way the design's uppercase labels are, without uppercasing the
// string itself (the words are part of the app's accessible text).
func labelText(text string, col s.Color) ui.Element {
	return ui.Text(text).Style(s.Font(MonoFont), s.FontSize(TypeLabel), s.FontWeight(500), s.LetterSpacing(0.6), s.TextColor(col), s.SingleLine(true))
}

// strongText is the shell's inline emphasis: the word that leads a card, a
// panel or a message. It stays on the workhorse face so a heading never
// changes family in the middle of a panel.
func strongText(text string, col s.Color) ui.Element {
	return ui.Text(text).Style(s.Font(MonoFont), s.FontSize(TypeInput), s.FontWeight(600), s.TextColor(col))
}

// sheetTitle is a sheet's title. A title in a different face from the body
// it heads reads as a second, unrelated panel, so it keeps the body face.
func sheetTitle(text string, col s.Color) ui.Element {
	return ui.Text(text).Style(s.Font(MonoFont), s.FontSize(TypeTitle), s.FontWeight(600), s.TextColor(col))
}

// windowTitle is the title in the app's toolbar. The toolbar is part of the
// workbench, not a display headline, so it keeps the workbench face.
func windowTitle(text string, col s.Color) ui.Element {
	return ui.Text(text).Style(s.Font(MonoFont), s.FontSize(TypeTitle), s.FontWeight(600), s.LetterSpacing(-.1), s.TextColor(col), s.SingleLine(true))
}

// Section labels use sentence case; the right value is meaningful metadata.
func sectionLabel(p Palette, title, detail string) {
	ui.Row().Style(s.Width(s.Fill), s.Padding(12, panelPad, 7, panelPad), s.Align(s.Center)).Children(func() {

		ui.Box().Style(s.Width(3), s.Height(10), s.Background(p.Accent), s.NoShrink(true))
		ui.Box().Style(s.Width(7), s.NoShrink(true))
		labelText(title, p.InkMuted)
		if detail != "" {
			ui.Box().Style(s.Grow(1))
			labelText(detail, p.InkMuted)
		}
	})
}

func hairlineH(p Palette) {

	ui.Box().Style(s.Height(1), s.Width(s.Fill), s.Background(p.Hairline), s.NoShrink(true))
}

// signalDot is the one chromatic mark the design allows on a quiet row.
func signalDot(col s.Color, size float32) {
	ui.Box().Style(s.Width(size), s.Height(size), s.Radius(size/2), s.Background(col), s.NoShrink(true))
}

// badge is a compact telemetry chip: a hairline box carrying a monospaced
// word in a signal tone.
func badge(p Palette, text string, col s.Color) ui.Element {

	return ui.Row().Style(s.NoShrink(true), s.Align(s.Center), s.Padding(Space1, Space3), s.Radius(RadiusChip), s.BorderWidth(1), s.BorderColor(p.Hairline), s.Background(p.Surface)).Children(func() {
		mono(ui.Text(text)).Style(s.FontSize(TypeBadge), s.FontWeight(600), s.LetterSpacing(0.5), s.TextColor(col), s.SingleLine(true))
	})
}

// segmentedMeter draws the context bar as discrete cells, like the mock's
// saturation strip. used/total come from fx's usage report; there is no
// animation and no invented headroom.
func segmentedMeter(p Palette, used, total int, cells int) {
	if total <= 0 || cells <= 0 {
		return
	}
	ratio := float64(used) / float64(total)
	if ratio < 0 {
		ratio = 0
	}
	if ratio > 1 {
		ratio = 1
	}
	filled := int(ratio*float64(cells) + 0.5)
	col := p.Accent
	if ratio >= 0.8 {
		col = p.Warn
	}
	ui.Row().Style(s.Width(s.Fill), s.Height(7), s.Align(s.Center), s.Gap(2)).Children(func() {
		for i := 0; i < cells; i++ {
			cell := p.Hairline
			if i < filled {
				cell = col
			}

			ui.Box().Style(s.Grow(1), s.Height(5), s.Radius(1), s.Background(cell))
		}
	})
}

// Compact inline metrics leave the vertical space to the terminal. The
// numbers are named because the agent strip decides what fits from the same
// arithmetic it lays out with (statWidth, fitAgent): a label at statLabelSize,
// a value at statValueSize, one gutter between them and statPad on each side.
const (
	statLabelSize = TypeLabel
	statValueSize = TypeControl
	statGap       = 5
	statPad       = Space4
)

// statWidth is the room a stat block asks for, by the same arithmetic.
func statWidth(label, value string) float32 {
	w := float32(2 * statPad)
	if label != "" {

		text := ui.ShapeText(label, s.Of(s.Font(MonoFont), s.FontSize(statLabelSize)), 0).Width
		w += text
	}
	if value != "" {
		text := ui.ShapeText(value, s.Of(s.Font(MonoFont), s.FontSize(statValueSize)), 0).Width
		w += text
	}
	if label != "" && value != "" {
		w += statGap
	}
	return w
}

func statBlock(p Palette, label, value string, grow bool) {
	statBlockValue(p, label, value, grow, p.InkStrong)
}
func statBlockValue(p Palette, label, value string, grow bool, vc s.Color) {
	row := ui.Row().Style(s.Align(s.Center), s.Padding(0, statPad), s.Gap(statGap), s.MinWidth(0))
	if grow {

		row.Style(s.Grow(1))
	}
	row.Children(func() {
		if label != "" {

			ui.Text(label).Style(s.FontSize(statLabelSize), s.TextColor(p.InkMuted), s.SingleLine(true))
		}
		if value != "" {
			ui.Text(value).Style(s.FontSize(statValueSize), s.TextColor(vc), s.SingleLine(true))
		}
	})
}

var (
	shellLightTheme   = styledTheme(ui.LightTheme(), palette(ui.LightTheme()), false)
	shellDarkTheme    = styledTheme(ui.DarkTheme(), palette(ui.DarkTheme()), false)
	shellEmeraldTheme = styledTheme(ui.DarkTheme(), emeraldPalette, true)
)

// The scoped Preferences preview resolves these tokens at paint time.
var themedPalette = Palette{
	Window: s.Palette.Background, Surface: s.Palette.Surface,
	SurfaceHi: s.Palette.SurfaceHover, Sunken: s.Palette.SurfacePressed,
	Ink: s.Palette.Text, InkStrong: s.Palette.Text, InkMuted: s.Palette.TextMuted,
	InkFaint: s.Palette.TextMuted, Hairline: s.Palette.Border.Alpha(.5), Edge: s.Palette.Border,
	Accent: s.Palette.Accent, OnInk: s.Palette.InverseText, AccentOnBar: s.Palette.TextMuted,
	OK: s.Palette.Success, Warn: s.Palette.Warning, Danger: s.Palette.Danger,
	Scrim: s.Palette.Background.Alpha(.45), SheetShadow: s.Palette.Inverse.Alpha(.2),
}

// ApplyTheme shares appearance between the app palette and stock controls.
func ApplyTheme(appearance string) {
	c := ui.Current()
	switch prefs.Appearance(appearance) {
	case prefs.AppearanceDark, "Dark":
		c.SetTheme(shellDarkTheme)
	case prefs.AppearanceLight, "Light":
		c.SetTheme(shellLightTheme)
	case prefs.AppearanceEmerald:
		c.SetTheme(shellEmeraldTheme)
	default:
		c.SetThemes(shellLightTheme, shellDarkTheme)
	}
}

func styledTheme(base *ui.Theme, p Palette, emerald bool) *ui.Theme {
	t := *base
	if emerald {
		t.Accent, t.AccentText = p.Accent, p.OnAccent
		t.Focus, t.Warning = p.Accent, p.Warn
	} else {
		t.Accent, t.AccentText = p.Ink, p.OnInk
		t.Focus = p.Edge
	}
	t.Background, t.Surface = p.Window, p.Surface
	t.SurfaceHover, t.SurfacePressed = p.SurfaceHi, p.Sunken
	t.Border, t.Text, t.TextMuted = p.Edge, p.Ink, p.InkMuted
	t.AccentHover, t.AccentPressed = p.AccentHover, p.AccentHover
	t.Selection = p.SurfaceHi
	t.Inverse, t.InverseText, t.Success, t.Danger = p.Ink, p.OnInk, p.OK, p.Danger
	t.Radius, t.FontSize = RadiusControl, TypeTitle
	// Body, controls, sidebar navigation and prose share the design's
	// workhorse face; top-level headings and modal titles opt into Geist.
	t.Font = MonoFont
	return &t
}

// TerminalColors allows the host to match the embedded terminal to this shell.
func TerminalColors(dark bool, appearance prefs.Appearance) (background, foreground, selection s.Color) {
	if appearance == prefs.AppearanceEmerald {
		return emeraldPalette.TermBG, emeraldPalette.TermText, emeraldPalette.SurfaceHi
	}
	t := ui.LightTheme()
	if dark {
		t = ui.DarkTheme()
	}
	p := palette(t)
	return p.TermBG, p.TermText, p.SurfaceHi
}

// EmeraldTerminalANSI is the terminal's standard and bright color ramps.
func EmeraldTerminalANSI() [16]s.Color {
	p := emeraldPalette
	return [16]s.Color{
		p.Sunken, s.Hex("#E88984"), s.Hex("#8ACB70"), s.Hex("#DEC072"),
		s.Hex("#84BCEC"), s.Hex("#B6A0DA"), s.Hex("#51C4BD"), p.InkMuted,
		s.Hex("#7F9BA2"), p.Danger, p.OK, p.Warn,
		s.Hex("#ADD8FC"), p.Purple, p.Accent, p.InkStrong,
	}
}
