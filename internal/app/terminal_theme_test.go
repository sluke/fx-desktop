package app

import (
	"testing"

	"fx-desktop/internal/app/chrome"
	"fx-desktop/internal/prefs"
)

func TestTerminalThemesMatchWorkSurface(t *testing.T) {
	light, dark := terminalThemes(prefs.AppearanceSystem)
	for i, theme := range []bool{false, true} {
		bg, fg, selection := chrome.TerminalColors(theme, prefs.AppearanceSystem)
		got := light
		if i == 1 {
			got = dark
		}
		if got.Background != bg || got.Foreground != fg || got.Selection != selection || got.CursorText != bg || got.Cursor != fg {
			t.Fatalf("dark=%v terminal differs from shell", theme)
		}
	}
	_, emerald := terminalThemes(prefs.AppearanceEmerald)
	bg, fg, selection := chrome.TerminalColors(true, prefs.AppearanceEmerald)
	if emerald.Background != bg || emerald.Foreground != fg || emerald.Selection != selection ||
		emerald.CursorText != bg || emerald.Cursor != fg || emerald.Background == dark.Background ||
		emerald.Palette == dark.Palette {
		t.Fatal("Emerald terminal lacks its own work surface and ANSI ramp")
	}
}

func TestTerminalAppearanceNotifiesOnlyChanges(t *testing.T) {
	var a terminalAppearance
	if changed, _ := a.observe(false, false); changed {
		t.Fatal("startup already probes the terminal; do not inject an unsolicited reply")
	}
	if changed, _ := a.observe(false, false); changed {
		t.Fatal("an ordinary redraw must not write to the process")
	}
	changed, first := a.observe(true, false)
	if !changed || string(appearanceReport(true)) != "\x1b[?997;1n" {
		t.Fatal("dark change must notify fx")
	}
	if changed, _ := a.observe(true, false); changed {
		t.Fatal("repeated build must not repeat the report")
	}
	changed, second := a.observe(true, true)
	if !changed || second <= first {
		t.Fatal("Dark to Emerald must notify fx so it probes the new background")
	}
	changed, third := a.observe(false, false)
	if !changed || third <= second || string(appearanceReport(false)) != "\x1b[?997;2n" {
		t.Fatal("light change must supersede a queued dark notification")
	}
}
