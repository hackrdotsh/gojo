package ui

import "testing"

func TestStripDescriptionComments(t *testing.T) {
	raw := "Fix the parser\r\n\nKeep # inline text\n\n" + descriptionTemplateNote
	if got := stripDescriptionComments(raw); got != "Fix the parser\n\nKeep # inline text" {
		t.Fatalf("got %q", got)
	}
}

func TestEditorCommand(t *testing.T) {
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "code --wait")
	cmd := editorCommand("/tmp/msg.txt")
	if got := cmd.Args; len(got) != 3 || got[0] != "code" || got[1] != "--wait" || got[2] != "/tmp/msg.txt" {
		t.Fatalf("args = %v", got)
	}
	t.Setenv("VISUAL", "nvim")
	if got := editorCommand("f").Args; got[0] != "nvim" {
		t.Fatalf("VISUAL should win: %v", got)
	}
}
