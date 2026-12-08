package workspace

import "testing"

func TestRound2Task4WindowsLocalPathRejectsDriveRelativeAndReservedDevices(t *testing.T) {
	rejected := []string{
		"",
		".",
		"..",
		"../secret.txt",
		`C:..\..\..\Windows\win.ini`,
		"C:relative.txt",
		`C:\Windows\win.ini`,
		`\Windows\win.ini`,
		"/etc/passwd",
		"CON",
		"con",
		"CON.txt",
		"PRN",
		"AUX",
		"NUL",
		"COM1",
		"com9.log",
		"LPT1",
		"sub/COM2",
		"sub/NUL.md",
		"bad\x00name",
	}
	for _, tok := range rejected {
		if isWindowsLocalPath(tok) {
			t.Errorf("isWindowsLocalPath(%q) = true, want false", tok)
		}
	}

	allowed := []string{
		"main.go",
		"internal/app/chat.go",
		"console.go",
		"common.go",
		"null.txt",
		"com10.txt",
		"a/b/c.md",
	}
	for _, tok := range allowed {
		if !isWindowsLocalPath(tok) {
			t.Errorf("isWindowsLocalPath(%q) = false, want true", tok)
		}
	}
}

func TestRound2Task4ResolvePathRejectsNullByteAndDot(t *testing.T) {
	project := t.TempDir()
	for _, tok := range []string{"", ".", "..", "a\x00b", "/abs/path"} {
		if _, ok := ResolvePath(project, tok); ok {
			t.Errorf("ResolvePath(%q) unexpectedly succeeded", tok)
		}
	}
}
