package read

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"unicode/utf8"

	"fx-desktop/internal/workspace"
)

func TestMentionDistinguishesInvalidUTF8FromReplacementRune(t *testing.T) {
	project := t.TempDir()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is required for the picker")
	}
	if out, err := exec.Command(git, "init", "-q", project).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	raw, unicode := "bad\xff name", "bad� name"
	for name, body := range map[string]string{raw: "raw byte file", unicode: "Unicode file"} {
		if err := os.WriteFile(filepath.Join(project, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	ctx := context.Background()
	files, err := ListFiles(ctx, project)
	if err != nil || len(files) != 2 {
		t.Fatalf("picker files = %+v, %v", files, err)
	}
	names := make(map[string]string)
	for _, file := range files {
		names[file.Path] = file.Name
	}
	if names[raw] != "bad\\xff name" || names[unicode] != unicode {
		t.Fatalf("picker lost file identity: %q", names)
	}

	draft := workspace.FormatMention(raw) + workspace.FormatMention(unicode)
	mentions, err := Resolve(ctx, project, draft)
	if !utf8.ValidString(draft) || err != nil || len(mentions) != 2 {
		t.Fatalf("Resolve(%q) = %+v, %v", draft, mentions, err)
	}
	if mentions[0].Path != raw || mentions[0].Text != "raw byte file" ||
		mentions[1].Path != unicode || mentions[1].Text != "Unicode file" {
		t.Fatalf("wrong file contents or identities: %+v", mentions)
	}
}
