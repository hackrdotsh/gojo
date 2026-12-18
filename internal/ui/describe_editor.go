package ui

import (
	"os"
	"os/exec"
	"runtime"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// descriptionTemplateNote is appended to the file editDescriptionCmd opens.
// butter prints only a description's first line, so gojo can't show the rest.
const descriptionTemplateNote = "# Lines starting with # are ignored.\n" +
	"# gojo can show only the first line, so saving replaces the whole description.\n"

// editDescriptionCmd edits changeID's description for backends without an
// editor flow of their own: it opens $VISUAL or $EDITOR on a temporary file
// holding the current description, then applies the result with Describe.
// An unchanged file leaves the description alone.
func (m Model) editDescriptionCmd(changeID string) tea.Cmd {
	fail := func(err error) tea.Cmd {
		return func() tea.Msg { return describeFinishedMsg{changeID: changeID, err: err} }
	}
	r := m.runner
	current, err := r.Description(changeID)
	if err != nil {
		return fail(err)
	}
	file, err := os.CreateTemp("", "gojo-describe-*.txt")
	if err != nil {
		return fail(err)
	}
	path := file.Name()
	_, err = file.WriteString(current + "\n\n" + descriptionTemplateNote)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(path)
		return fail(err)
	}

	return tea.ExecProcess(editorCommand(path), func(err error) tea.Msg {
		defer os.Remove(path)
		if err != nil {
			return describeFinishedMsg{changeID: changeID, err: err}
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return describeFinishedMsg{changeID: changeID, err: err}
		}
		message := stripDescriptionComments(string(raw))
		if message == strings.TrimSpace(current) {
			return describeFinishedMsg{changeID: changeID}
		}
		return describeFinishedMsg{changeID: changeID, err: r.Describe(changeID, message)}
	})
}

// editorCommand opens path in $VISUAL, $EDITOR, or the platform's default
// editor. The variable may carry arguments, such as "code --wait".
func editorCommand(path string) *exec.Cmd {
	editor := os.Getenv("VISUAL")
	if strings.TrimSpace(editor) == "" {
		editor = os.Getenv("EDITOR")
	}
	words := strings.Fields(editor)
	if len(words) == 0 {
		words = []string{"vi"}
		if runtime.GOOS == "windows" {
			words = []string{"notepad"}
		}
	}
	return exec.Command(words[0], append(words[1:], path)...)
}

// stripDescriptionComments drops # comment lines and surrounding blank lines.
func stripDescriptionComments(raw string) string {
	var kept []string
	for _, line := range strings.Split(raw, "\n") {
		if !strings.HasPrefix(line, "#") {
			kept = append(kept, strings.TrimRight(line, "\r"))
		}
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}
