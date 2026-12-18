package ui

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"gojo/internal/config"
	"gojo/internal/vcs"
)

// stripView renders the model and strips ANSI for assertions.
func stripView(m Model) string {
	return ansi.Strip(m.View().Content)
}

// step applies a message and synchronously drains plain (closure) commands
// so deterministic flows (boot → refresh) settle. Batch/Tick/Exec commands
// are not executed.
func step(t *testing.T, m Model, msg tea.Msg) Model {
	t.Helper()
	next, cmd := m.Update(msg)
	m = next.(Model)
	if cmd == nil {
		return m
	}
	// Best-effort: run the command if it is a simple producer.
	if msg := cmd(); msg != nil {
		next, _ = m.Update(msg)
		m = next.(Model)
	}
	return m
}

func bootedModel(t *testing.T) Model {
	t.Helper()
	cfg, err := config.LoadConfig()
	if err != nil {
		t.Skipf("not in a jj repo: %v", err)
	}
	m := NewModel()
	m = step(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	m = step(t, m, bootMsg{cfg: cfg})
	return m
}

// TestBootErrorQuit verifies that the user can escape from an unrecoverable
// boot error (e.g. no .jj directory) by pressing q, esc, or ctrl+c, instead
// of being trapped in the alt screen with no way out.
func TestBootErrorQuit(t *testing.T) {
	m := NewModel()
	m = step(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	m = step(t, m, bootMsg{err: errors.New("no .jj directory found")})

	if m.ready {
		t.Fatal("model should not be ready after boot error")
	}
	if m.bootErr == "" {
		t.Fatal("bootErr should be set after boot error")
	}

	// The error and a quit hint should be visible.
	plain := stripView(m)
	if !strings.Contains(plain, "no .jj directory found") {
		t.Fatalf("view missing boot error: %s", plain)
	}
	if !strings.Contains(plain, "q") || !strings.Contains(plain, "ctrl+c") {
		t.Fatalf("view missing quit hint: %s", plain)
	}

	// q should produce a quit command.
	_, cmd := m.Update(keyPress("q"))
	if cmd == nil {
		t.Fatal("q did not produce a quit command from boot error screen")
	}

	// esc should produce a quit command.
	_, cmd = m.Update(keyCode(tea.KeyEscape))
	if cmd == nil {
		t.Fatal("esc did not produce a quit command from boot error screen")
	}

	// ctrl+c should produce a quit command.
	_, cmd = m.Update(keyCtrl('c'))
	if cmd == nil {
		t.Fatal("ctrl+c did not produce a quit command from boot error screen")
	}

	// A random key should be swallowed (no command, no panic).
	_, cmd = m.Update(keyPress("x"))
	if cmd != nil {
		t.Error("random key should not produce a command from boot error screen")
	}
}

func TestFileViewPickerBlameHistory(t *testing.T) {
	m := bootedModel(t)

	// Enter the file view (synthetic file list, no subprocess needed).
	m.view = viewFile
	m = step(t, m, fileListMsg{files: []string{"a/b.go", "a/c.go", "main.go"}})

	if m.fileView.phase != filePicker {
		t.Fatalf("expected picker phase, got %v", m.fileView.phase)
	}
	// Tree: dir "a" (expanded) + b.go + c.go, then root file main.go.
	if len(m.fileView.rows) < 4 {
		t.Fatalf("expected >=4 visible rows, got %d (%+v)", len(m.fileView.rows), m.fileView.rows)
	}
	// Move down to the first file inside a/ (index 1) and open it.
	m = step(t, m, keyCode(tea.KeyDown))
	if m.fileView.rows[m.fileView.cursor].node.full == "" {
		t.Fatalf("cursor not on a file: %+v", m.fileView.rows[m.fileView.cursor].node)
	}
	m = step(t, m, keyCode(tea.KeyEnter))

	// Annotate result arrives asynchronously; feed it directly.
	// Lines 1-2 are commit mwqwmwpp (multi-line section, has a description);
	// line 3 is commit kxmyusxx (single-line section, has a description, so it
	// expands and highlights line 4 too); line 4 is commit nwmqpxkp.
	ann := []vcs.AnnotateLine{
		{ChangeID: "mwqwmwpp", CommitID: "b2fe214a", Author: "hackr@hackr.sh", LineNo: 1, Description: "Rewrite gojo", Text: "package main"},
		{ChangeID: "mwqwmwpp", CommitID: "b2fe214a", Author: "hackr@hackr.sh", LineNo: 2, Description: "Rewrite gojo", Text: ""},
		{ChangeID: "kxmyusxx", CommitID: "aa0100ff", Author: "al@ice.gg", LineNo: 3, Description: "add main", Text: "func main() {}"},
		{ChangeID: "nwmqpxkp", CommitID: "11ff00bb", Author: "bo@b.io", LineNo: 4, Description: "doc", Text: "// done"},
	}
	m = step(t, m, fileAnnotateMsg{path: "a/b.go", lines: ann})
	if m.fileView.phase != fileBlame {
		t.Fatalf("expected blame phase, got %v", m.fileView.phase)
	}

	// The rendered blame view shows the email (not the truncated username)
	// and the commit description on the line below it.
	view := stripView(m)
	if !strings.Contains(view, "hackr@hackr.sh") {
		t.Fatalf("blame view missing email: %s", view)
	}
	if !strings.Contains(view, "Rewrite gojo") {
		t.Fatalf("blame view missing description: %s", view)
	}

	// Status bar shows the focused line's commit (git-blame style).
	bar := m.renderFileStatusBar()[0]
	if !strings.Contains(bar, "mwqwmwpp") || !strings.Contains(bar, "hackr@hackr.sh") {
		t.Fatalf("status bar missing blame info: %s", bar)
	}

	// Move down to line 3 (single-line section kxmyusxx). Its description
	// ("add main") shows on the line below and the section expands.
	m = step(t, m, keyCode(tea.KeyDown))
	m = step(t, m, keyCode(tea.KeyDown))
	bar = m.renderFileStatusBar()[0]
	if !strings.Contains(bar, "kxmyusxx") {
		t.Fatalf("status bar didn't follow cursor to new commit: %s", bar)
	}
	view = stripView(m)
	if !strings.Contains(view, "add main") {
		t.Fatalf("blame view missing single-line section description: %s", view)
	}

	// 'h' opens file history.
	m = step(t, m, keyPress("h"))
	m = step(t, m, fileHistoryMsg{entries: []vcs.LogEntry{{ChangeID: "kxmyusxx", CommitID: "aa0100ff", Subject: "edit b"}}})
	if m.fileView.phase != fileHistory {
		t.Fatalf("expected history phase, got %v", m.fileView.phase)
	}

	// esc returns to blame; q from blame steps back to the picker. In the
	// picker q starts fuzzy search, while esc closes it and then leaves.
	m = step(t, m, keyCode(tea.KeyEsc))
	if m.fileView.phase != fileBlame {
		t.Fatalf("expected blame phase after esc from history, got %v", m.fileView.phase)
	}
	m = step(t, m, keyPress("q"))
	if m.fileView.phase != filePicker {
		t.Fatalf("expected picker phase after q from blame, got %v", m.fileView.phase)
	}
	m = step(t, m, keyPress("q"))
	if !m.fileView.fzfActive || m.fileView.fzfQuery != "q" {
		t.Fatalf("q did not start fuzzy search: active=%v query=%q", m.fileView.fzfActive, m.fileView.fzfQuery)
	}
	m = step(t, m, keyCode(tea.KeyEsc))
	m = step(t, m, keyCode(tea.KeyEsc))
	if m.view != viewLog {
		t.Fatalf("expected esc to return to log view, got %v", m.view)
	}
}

func TestViewBootAndLayout(t *testing.T) {
	m := bootedModel(t)

	if !m.ready {
		t.Fatal("model not ready after boot")
	}
	if len(m.entries) == 0 {
		t.Fatal("no log entries loaded")
	}

	view := m.View().Content
	lines := strings.Split(view, "\n")
	if len(lines) != 30 {
		t.Errorf("view has %d lines, want 30", len(lines))
	}

	plain := ansi.Strip(view)
	if !strings.Contains(plain, "◆ gojo") {
		t.Error("top bar missing app name")
	}
	// Help bar keybinds present.
	for _, want := range []string{"diff", "describe", "bookmark", "git", "quit"} {
		if !strings.Contains(plain, want) {
			t.Errorf("help bar missing %q", want)
		}
	}
	// First change id should render in the log.
	if !strings.Contains(plain, m.entries[0].ChangeID) {
		t.Errorf("log missing change id %q", m.entries[0].ChangeID)
	}
}

// TestEnterOnElidedEdgeLineTogglesAllRevs verifies that navigating down onto
// a "~" elided edge line and pressing enter toggles the all-revisions mode.
func TestEnterOnElidedEdgeLineTogglesAllRevs(t *testing.T) {
	m := NewModel()
	m.ready = true
	m.width = 100
	m.height = 30
	m.view = viewLog
	m.entries = []vcs.LogEntry{
		{ChangeID: "aaaa0000", CommitID: "c0ffee01", Subject: "first",
			EdgeLines: []string{"~  (elided revisions)"}},
		{ChangeID: "bbbb1111", CommitID: "c0ffee02", Subject: "second"},
	}

	// Cursor starts on entry 0. Press j to step onto the ~ edge line.
	m = step(t, m, keyPress("j"))
	if m.logEdgeCursor != 0 {
		t.Fatalf("logEdgeCursor = %d, want 0 after stepping onto ~ line", m.logEdgeCursor)
	}
	if m.cursor != 0 {
		t.Fatalf("cursor = %d, want 0 (should not have moved to next entry)", m.cursor)
	}

	// Now enter should toggle all-revisions, not open the diff.
	m2, cmd := m.Update(keyCode(tea.KeyEnter))
	m = m2.(Model)
	if !m.showAllRev {
		t.Fatal("enter on ~ edge line did not toggle showAllRev on")
	}
	if m.diffOpen {
		t.Error("enter on ~ edge line should not open the diff")
	}
	if m.message != "showing all revisions" {
		t.Errorf("message = %q, want %q", m.message, "showing all revisions")
	}
	if cmd == nil {
		t.Error("toggling showAllRev should produce a refresh command")
	}
}

// TestEnterOnElidedEntryOpensDiff verifies that enter on an entry that has
// elided edge lines but whose edge cursor is not active opens the diff as
// usual (the toggle only happens when the ~ line is highlighted).
func TestEnterOnElidedEntryOpensDiff(t *testing.T) {
	m := NewModel()
	m.ready = true
	m.width = 100
	m.height = 30
	m.view = viewLog
	m.entries = []vcs.LogEntry{
		{ChangeID: "aaaa0000", CommitID: "c0ffee01", Subject: "first",
			EdgeLines: []string{"~  (elided revisions)"}},
		{ChangeID: "bbbb1111", CommitID: "c0ffee02", Subject: "second"},
	}

	// logEdgeCursor is -1 (on the entry, not the edge line).
	m2, _ := m.Update(keyCode(tea.KeyEnter))
	m = m2.(Model)
	if !m.diffOpen {
		t.Fatal("enter on entry with elided lines but no edge cursor should open the diff")
	}
	if m.showAllRev {
		t.Error("enter on entry (not edge line) should not toggle showAllRev")
	}
}

// TestEnterOnNonElidedEntryOpensDiff verifies that enter on an entry without
// elided edge lines opens the diff as usual.
func TestEnterOnNonElidedEntryOpensDiff(t *testing.T) {
	m := NewModel()
	m.ready = true
	m.width = 100
	m.height = 30
	m.view = viewLog
	m.entries = []vcs.LogEntry{
		{ChangeID: "aaaa0000", CommitID: "c0ffee01", Subject: "first"},
		{ChangeID: "bbbb1111", CommitID: "c0ffee02", Subject: "second"},
	}

	m2, _ := m.Update(keyCode(tea.KeyEnter))
	m = m2.(Model)
	if !m.diffOpen {
		t.Fatal("enter on non-elided entry should open the diff")
	}
	if m.showAllRev {
		t.Error("enter on non-elided entry should not toggle showAllRev")
	}
}

// TestLogEdgeCursorNavigation verifies the j/k stepping onto and off of "~"
// elided edge lines: j from entry → edge line, k from edge line → entry,
// j from edge line → next entry, k from next entry → previous entry.
func TestLogEdgeCursorNavigation(t *testing.T) {
	m := NewModel()
	m.ready = true
	m.width = 100
	m.height = 30
	m.view = viewLog
	m.entries = []vcs.LogEntry{
		{ChangeID: "aaaa0000", CommitID: "c0ffee01", Subject: "first",
			EdgeLines: []string{"~  (elided revisions)"}},
		{ChangeID: "bbbb1111", CommitID: "c0ffee02", Subject: "second"},
	}

	// j from entry 0 → step onto ~ edge line (cursor stays, edgeCursor=0).
	m = step(t, m, keyPress("j"))
	if m.cursor != 0 || m.logEdgeCursor != 0 {
		t.Fatalf("after j onto ~: cursor=%d edgeCursor=%d, want 0/0", m.cursor, m.logEdgeCursor)
	}

	// k from edge line → back to entry (edgeCursor=-1, cursor stays).
	m = step(t, m, keyPress("k"))
	if m.cursor != 0 || m.logEdgeCursor != -1 {
		t.Fatalf("after k back: cursor=%d edgeCursor=%d, want 0/-1", m.cursor, m.logEdgeCursor)
	}

	// j onto edge line again, then j → next entry (cursor=1, edgeCursor=-1).
	m = step(t, m, keyPress("j"))
	m = step(t, m, keyPress("j"))
	if m.cursor != 1 || m.logEdgeCursor != -1 {
		t.Fatalf("after j past ~: cursor=%d edgeCursor=%d, want 1/-1", m.cursor, m.logEdgeCursor)
	}
}

// TestLogEdgeCursorResetsOnOtherKeys verifies that pressing any key other than
// j/k/enter resets the edge cursor to -1.
func TestLogEdgeCursorResetsOnOtherKeys(t *testing.T) {
	m := NewModel()
	m.ready = true
	m.width = 100
	m.height = 30
	m.view = viewLog
	m.entries = []vcs.LogEntry{
		{ChangeID: "aaaa0000", CommitID: "c0ffee01", Subject: "first",
			EdgeLines: []string{"~  (elided revisions)"}},
		{ChangeID: "bbbb1111", CommitID: "c0ffee02", Subject: "second"},
	}

	// Step onto ~ edge line.
	m = step(t, m, keyPress("j"))
	if m.logEdgeCursor != 0 {
		t.Fatalf("edgeCursor = %d, want 0", m.logEdgeCursor)
	}

	// Press 'd' (describe) — should reset edge cursor.
	// (We can't actually run the editor, but the key should be handled and
	// edge cursor reset.)
	m2, _ := m.Update(keyPress("x"))
	m = m2.(Model)
	if m.logEdgeCursor != -1 {
		t.Errorf("edgeCursor = %d after non-nav key, want -1", m.logEdgeCursor)
	}
}

func TestNavigationAndHelp(t *testing.T) {
	m := bootedModel(t)

	// Toggle help.
	m = step(t, m, keyPress("?"))
	if m.view != viewHelp {
		t.Fatal("? did not open help")
	}
	plain := stripView(m)
	// Top of the help page: title bar + first sections.
	if !strings.Contains(plain, "gojo help") || !strings.Contains(plain, "Global") || !strings.Contains(plain, "Log View") {
		t.Error("help view content missing")
	}

	// Scroll help down then close.
	m = step(t, m, keyPress("j"))
	m = step(t, m, keyPress("q"))
	if m.view != viewLog {
		t.Error("q did not close help")
	}

	// Cursor down should move within bounds.
	start := m.cursor
	m = step(t, m, keyPress("j"))
	if len(m.entries) > 1 && m.cursor != start+1 {
		t.Errorf("cursor = %d, want %d", m.cursor, start+1)
	}
}

func TestBookmarkModeRendering(t *testing.T) {
	m := bootedModel(t)

	// Enter bookmark mode.
	m = step(t, m, keyPress("b"))
	if !m.bookmarkMode {
		t.Fatal("b did not enter bookmark mode")
	}
	if !strings.Contains(stripView(m), "[bookmark mode]") {
		t.Error("status bar missing bookmark menu")
	}

	// Choose create, type a name.
	m = step(t, m, keyPress("c"))
	for _, r := range "feat" {
		m = step(t, m, keyPress(string(r)))
	}
	if m.bookmarkInput != "feat" {
		t.Errorf("bookmark input = %q, want feat", m.bookmarkInput)
	}
	if !strings.Contains(stripView(m), "create: feat") {
		t.Error("status bar missing create prompt with input")
	}

	// Escape clears the action, escape again exits bookmark mode.
	m = step(t, m, keyCode(tea.KeyEscape))
	if m.bookmarkAction != "" {
		t.Error("escape did not clear action")
	}
	m = step(t, m, keyCode(tea.KeyEscape))
	if m.bookmarkMode {
		t.Error("escape did not exit bookmark mode")
	}
}

func TestRebaseModeFlow(t *testing.T) {
	m := bootedModel(t)
	if len(m.entries) < 2 {
		t.Skip("need at least two revisions")
	}

	// Pick up the selected commit as the rebase source.
	m = step(t, m, keyPress("r"))
	if !m.rebaseMode {
		t.Fatal("r did not enter rebase mode")
	}
	if m.rebaseSource != 0 {
		t.Errorf("rebaseSource = %d, want 0", m.rebaseSource)
	}
	if m.rebaseDest == m.rebaseSource {
		t.Error("destination should not start equal to source")
	}
	plain := stripView(m)
	if !strings.Contains(plain, "[rebase]") {
		t.Error("status bar missing rebase menu")
	}
	if !strings.Contains(plain, "● moving") || !strings.Contains(plain, "◀ onto") {
		t.Error("log missing source/destination markers")
	}

	// Toggle scope (-r → -s) and cycle placement (onto → after).
	m = step(t, m, keyPress("s"))
	if !m.rebaseSubtree {
		t.Error("s did not toggle subtree scope")
	}
	m = step(t, m, keyCode(tea.KeyTab))
	if m.rebasePlace != 1 {
		t.Errorf("rebasePlace = %d, want 1 (after)", m.rebasePlace)
	}
	if !strings.Contains(stripView(m), "◀ after") {
		t.Error("destination marker did not update to 'after'")
	}

	// Escape cancels without leaving rebase mode active.
	m = step(t, m, keyCode(tea.KeyEscape))
	if m.rebaseMode {
		t.Error("esc did not exit rebase mode")
	}
}

func TestRevertModeFlow(t *testing.T) {
	m := bootedModel(t)
	if len(m.entries) < 2 {
		t.Skip("need at least two revisions")
	}

	m = step(t, m, keyPress("R"))
	if !m.rebaseMode || !m.rebaseRevert {
		t.Fatal("R did not enter revert mode")
	}
	plain := stripView(m)
	if !strings.Contains(plain, "[revert]") {
		t.Error("status bar missing revert menu")
	}
	if !strings.Contains(plain, "● reverting") {
		t.Error("log missing reverting source marker")
	}

	m = step(t, m, keyPress("s"))
	if m.rebaseSubtree {
		t.Error("s should not toggle subtree scope in revert mode")
	}
	m = step(t, m, keyCode(tea.KeyTab))
	if m.rebasePlace != 1 {
		t.Errorf("rebasePlace = %d, want 1 (after)", m.rebasePlace)
	}

	m = step(t, m, keyCode(tea.KeyEscape))
	if m.rebaseMode {
		t.Error("esc did not exit revert mode")
	}
	if m.message != "revert cancelled" {
		t.Errorf("message = %q, want %q", m.message, "revert cancelled")
	}

	m = step(t, m, keyPress("r"))
	if m.rebaseRevert {
		t.Error("r after R should enter plain rebase mode")
	}
}

func TestRevertDefaultDestination(t *testing.T) {
	withWC := []vcs.LogEntry{{ChangeID: "a"}, {ChangeID: "b"}, {ChangeID: "c", IsWorkingCopy: true}}
	noWC := []vcs.LogEntry{{ChangeID: "a"}, {ChangeID: "b"}, {ChangeID: "c"}}
	cases := []struct {
		name    string
		entries []vcs.LogEntry
		cursor  int
		want    int
	}{
		{"jumps to the working copy", withWC, 0, 2},
		{"source is the working copy", withWC, 2, 2},
		{"working copy not listed: next neighbour", noWC, 0, 1},
		{"working copy not listed: previous neighbour at the end", noWC, 2, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := step(t, NewModel(), tea.WindowSizeMsg{Width: 100, Height: 30})
			m.entries = c.entries
			m.cursor = c.cursor
			m = m.enterRebaseMode(true)
			if m.rebaseDest != c.want {
				t.Errorf("rebaseDest = %d, want %d", m.rebaseDest, c.want)
			}
		})
	}
}

func TestSquashModeFlow(t *testing.T) {
	m := bootedModel(t)
	if len(m.entries) < 2 {
		t.Skip("need at least two revisions")
	}

	// Pick up the selected commit as the squash source.
	m = step(t, m, keyPress("s"))
	if !m.squashMode {
		t.Fatal("s did not enter squash mode")
	}
	if m.squashSource != 0 {
		t.Errorf("squashSource = %d, want 0", m.squashSource)
	}
	if m.squashDest == m.squashSource {
		t.Error("destination should not start equal to source")
	}
	plain := stripView(m)
	if !strings.Contains(plain, "[squash]") {
		t.Error("status bar missing squash menu")
	}
	if !strings.Contains(plain, "● squashing") || !strings.Contains(plain, "◀ into") {
		t.Error("log missing source/destination markers")
	}

	// Destination moves within bounds.
	dest := m.squashDest
	m = step(t, m, keyPress("j"))
	if m.squashDest < 0 || m.squashDest >= len(m.entries) {
		t.Errorf("squashDest out of bounds: %d", m.squashDest)
	}
	_ = dest

	// Escape cancels without leaving squash mode active.
	m = step(t, m, keyCode(tea.KeyEscape))
	if m.squashMode {
		t.Error("esc did not exit squash mode")
	}
}

func TestGitModeRendering(t *testing.T) {
	m := bootedModel(t)
	m = step(t, m, keyPress("g"))
	if !m.gitMode {
		t.Fatal("g did not enter git mode")
	}
	if !strings.Contains(stripView(m), "[git mode]") {
		t.Error("status bar missing git menu")
	}
	// Enter remote submode.
	m = step(t, m, keyPress("r"))
	if !m.remoteMode {
		t.Fatal("r did not enter remote mode")
	}
	if !strings.Contains(stripView(m), "[git > remote]") {
		t.Error("status bar missing remote menu")
	}
}

func TestGitPushCustomInput(t *testing.T) {
	m := bootedModel(t)

	m = step(t, m, keyPress("g"))
	if !m.gitMode {
		t.Fatal("g did not enter git mode")
	}
	if !strings.Contains(stripView(m), "Push bookmark") {
		t.Error("git menu missing Push bookmark item")
	}

	// P opens the custom-push input; type "main origin".
	m = step(t, m, keyPress("P"))
	if !m.pushMode {
		t.Fatal("P did not enter push input mode")
	}
	if !strings.Contains(stripView(m), "[git > push]") {
		t.Error("status bar missing push prompt")
	}
	for _, r := range "main origin" {
		m = step(t, m, keyPress(string(r)))
	}
	if m.pushInput != "main origin" {
		t.Errorf("push input = %q, want \"main origin\"", m.pushInput)
	}

	// Enter closes both modes and queues the push (the batch's inner cmds are
	// not executed by step, so no jj subprocess runs).
	m = step(t, m, keyCode(tea.KeyEnter))
	if m.pushMode || m.gitMode {
		t.Error("enter did not close push input / git mode")
	}
	if n := len(m.busy); n == 0 || m.busy[n-1] != "pushing main → origin…" {
		t.Errorf("busy labels = %v, want last \"pushing main → origin…\"", m.busy)
	}
}

func TestGitPushCustomInputEscape(t *testing.T) {
	m := bootedModel(t)

	m = step(t, m, keyPress("g"))
	m = step(t, m, keyPress("P"))
	for _, r := range "ma" {
		m = step(t, m, keyPress(string(r)))
	}
	// esc returns to the git menu; a second esc exits git mode.
	m = step(t, m, keyCode(tea.KeyEscape))
	if m.pushMode {
		t.Error("esc did not leave push input mode")
	}
	if !m.gitMode {
		t.Error("esc should return to the git menu, not exit git mode")
	}
	if m.pushInput != "" {
		t.Errorf("push input = %q, want empty after esc", m.pushInput)
	}
	m = step(t, m, keyCode(tea.KeyEscape))
	if m.gitMode {
		t.Error("esc did not exit git mode")
	}
}

func TestTagModeRendering(t *testing.T) {
	m := bootedModel(t)

	// Enter tag mode.
	m = step(t, m, keyPress("t"))
	if !m.tagMode {
		t.Fatal("t did not enter tag mode")
	}
	if !strings.Contains(stripView(m), "[tag mode]") {
		t.Error("status bar missing tag menu")
	}

	// Choose set, type a name.
	m = step(t, m, keyPress("s"))
	for _, r := range "v2.0" {
		m = step(t, m, keyPress(string(r)))
	}
	if m.tagInput != "v2.0" {
		t.Errorf("tag input = %q, want v2.0", m.tagInput)
	}
	if !strings.Contains(stripView(m), "set to") || !strings.Contains(stripView(m), "v2.0") {
		t.Error("status bar missing set prompt with input")
	}

	// Escape clears the action, escape again exits tag mode.
	m = step(t, m, keyCode(tea.KeyEscape))
	if m.tagAction != "" {
		t.Error("escape did not clear action")
	}
	m = step(t, m, keyCode(tea.KeyEscape))
	if m.tagMode {
		t.Error("escape did not exit tag mode")
	}
}

// TestElevationPromptFlow checks that an elevatable failure surfaces a
// "retry with --flag?" prompt, that confirming runs the elevated retry, and
// that cancelling clears it.
func TestElevationPromptFlow(t *testing.T) {
	m := bootedModel(t)

	// Simulate an action failing with an immutability error that carries an
	// elevation request.
	retried := false
	req := &elevReq{
		flag:   "--ignore-immutable",
		reason: "target is immutable",
		retry:  func() tea.Cmd { retried = true; return nil },
	}
	m = step(t, m, actionDoneMsg{err: errors.New("is immutable"), elev: req})
	if m.pendingElev == nil {
		t.Fatal("elevation failure did not set pendingElev")
	}
	plain := stripView(m)
	if !strings.Contains(plain, "retry with") || !strings.Contains(plain, "--ignore-immutable") {
		t.Errorf("status bar missing elevation prompt: %q", plain)
	}
	if !strings.Contains(plain, "y confirm") || !strings.Contains(plain, "cancel") {
		t.Errorf("status bar missing confirm/cancel hints: %q", plain)
	}

	// Confirming runs the elevated retry.
	m = step(t, m, keyPress("y"))
	if m.pendingElev != nil {
		t.Error("confirm did not clear pendingElev")
	}
	if !retried {
		t.Error("confirm did not run the elevated retry closure")
	}
}

// TestElevationCancel checks that any non-confirm key cancels the prompt
// without running the retry.
func TestElevationCancel(t *testing.T) {
	m := bootedModel(t)
	retried := false
	req := &elevReq{
		flag:   "--allow-backwards",
		reason: "backwards",
		retry:  func() tea.Cmd { retried = true; return nil },
	}
	m = step(t, m, actionDoneMsg{err: errors.New("is immutable"), elev: req})
	if m.pendingElev == nil {
		t.Fatal("elevation failure did not set pendingElev")
	}

	m = step(t, m, keyCode(tea.KeyEscape))
	if m.pendingElev != nil {
		t.Error("esc did not cancel pendingElev")
	}
	if retried {
		t.Error("cancel should not run the retry closure")
	}
}

// TestDescribeImmutablePromptsElevation checks that pressing 'd' (editor
// describe) on an immutable commit offers an elevation retry instead of
// launching the editor and failing with an uncapturable error.
func TestDescribeImmutablePromptsElevation(t *testing.T) {
	m := bootedModel(t)
	if len(m.entries) == 0 {
		t.Skip("no entries")
	}
	// Force the selected entry to look immutable (the editor flow can't read
	// jj's error back, so detection relies on this flag).
	m.entries[m.cursor].IsImmutable = true
	changeID := m.entries[m.cursor].ChangeID

	m = step(t, m, keyPress("d"))
	if m.pendingElev == nil {
		t.Fatal("'d' on immutable commit did not surface an elevation prompt")
	}
	if m.pendingElev.flag != "--ignore-immutable" {
		t.Errorf("elev flag = %q, want --ignore-immutable", m.pendingElev.flag)
	}
	plain := stripView(m)
	if !strings.Contains(plain, "retry with") || !strings.Contains(plain, "--ignore-immutable") {
		t.Errorf("status bar missing elevation prompt: %q", plain)
	}

	// Confirming builds the elevated describe command (ExecProcess) for the
	// same change id.
	var cmd tea.Cmd
	m2, cmd := m.Update(keyPress("y"))
	mm := m2.(Model)
	if mm.pendingElev != nil {
		t.Error("confirm did not clear pendingElev")
	}
	if cmd == nil {
		t.Fatal("confirm did not produce an elevated describe command")
	}
	// We can't run the ExecProcess in a headless test; just confirm a command
	// was issued. The change id is baked into describeCmd, not inspectable here.
	_ = changeID
}

// aiTestModel returns a minimal model ready for AI-describe message tests.
// No jj repo or runner is needed — we only exercise message handlers and
// inspect the returned model/cmd without executing the commands.
func aiTestModel() Model {
	return Model{
		ready:           true,
		width:           100,
		height:          30,
		view:            viewLog,
		aiLoading:       map[string]bool{},
		aiDescribeQueue: []aiPendingDescribe{},
		entries: []vcs.LogEntry{
			{ChangeID: "abc12345", CommitID: "deadbeef", Subject: "test commit"},
		},
	}
}

// TestAIDescribeDedup verifies that pressing D twice on the same commit
// only dispatches one generation command; the second press is a no-op.
func TestAIDescribeDedup(t *testing.T) {
	m := aiTestModel()

	// First D press: should set aiLoading and return a command.
	m2, cmd := m.Update(keyPress("D"))
	m = m2.(Model)
	if !m.aiLoading["abc12345"] {
		t.Fatal("first D did not set aiLoading")
	}
	if cmd == nil {
		t.Fatal("first D did not produce a command")
	}

	// Second D press on the same commit: should be a no-op.
	m2, cmd2 := m.Update(keyPress("D"))
	m = m2.(Model)
	if cmd2 != nil {
		t.Error("second D on same commit should be a no-op, got a command")
	}
}

// TestAIDescribeQueueSerialization verifies that multiple aiGeneratedMsg
// messages are queued rather than launching concurrent describe applies.
func TestAIDescribeQueueSerialization(t *testing.T) {
	m := aiTestModel()

	// First generation completes: should start apply immediately.
	m.aiLoading["aaa"] = true
	m.aiLoading["bbb"] = true
	m2, cmd := m.Update(aiGeneratedMsg{changeID: "aaa", message: "msg-a"})
	m = m2.(Model)
	if !m.aiDescribeRunning {
		t.Error("first aiGeneratedMsg did not set aiDescribeRunning")
	}
	if len(m.aiDescribeQueue) != 0 {
		t.Errorf("queue should be empty, got %d items", len(m.aiDescribeQueue))
	}
	if cmd == nil {
		t.Fatal("first aiGeneratedMsg did not produce an apply command")
	}

	// Second generation completes while first is still running: should queue.
	m2, cmd2 := m.Update(aiGeneratedMsg{changeID: "bbb", message: "msg-b"})
	m = m2.(Model)
	if !m.aiDescribeRunning {
		t.Error("aiDescribeRunning should still be true")
	}
	if len(m.aiDescribeQueue) != 1 {
		t.Errorf("queue should have 1 item, got %d", len(m.aiDescribeQueue))
	}
	if m.aiDescribeQueue[0].changeID != "bbb" || m.aiDescribeQueue[0].message != "msg-b" {
		t.Errorf("queued item = %+v, want {bbb, msg-b}", m.aiDescribeQueue[0])
	}
	if cmd2 != nil {
		t.Error("second aiGeneratedMsg while apply running should not produce a command")
	}
}

// TestAIDescribeGenerateError verifies that a failed generation clears
// aiLoading and sets errMsg without touching the apply queue.
func TestAIDescribeGenerateError(t *testing.T) {
	m := aiTestModel()
	m.aiLoading["bad"] = true
	m.aiDescribeRunning = false

	m2, cmd := m.Update(aiGeneratedMsg{changeID: "bad", err: errors.New("API error")})
	m = m2.(Model)
	if m.aiLoading["bad"] {
		t.Error("aiLoading not cleared after generation error")
	}
	if m.errMsg == "" {
		t.Error("errMsg not set after generation error")
	}
	if cmd == nil || m.programReport.State != "error" {
		t.Error("generation error should report terminal error status")
	}
}

// TestAIDescribeApplySuccess verifies that a successful apply clears
// aiLoading, sets the success message, and drains the next queue item.
func TestAIDescribeApplySuccess(t *testing.T) {
	m := aiTestModel()
	m.aiLoading["aaa"] = true
	m.aiDescribeRunning = true
	// Pre-load a second item in the queue.
	m.aiDescribeQueue = []aiPendingDescribe{{changeID: "bbb", message: "msg-b"}}

	m2, cmd := m.Update(aiAppliedMsg{changeID: "aaa", message: "msg-a"})
	m = m2.(Model)
	if m.aiLoading["aaa"] {
		t.Error("aiLoading not cleared after successful apply")
	}
	if !strings.Contains(m.message, "aaa") || !strings.Contains(m.message, "msg-a") {
		t.Errorf("message = %q, want it to contain 'aaa' and 'msg-a'", m.message)
	}
	// Queue should be drained; next apply should fire.
	if len(m.aiDescribeQueue) != 0 {
		t.Errorf("queue should be empty after drain, got %d", len(m.aiDescribeQueue))
	}
	if !m.aiDescribeRunning {
		t.Error("aiDescribeRunning should be true after draining next item")
	}
	if cmd == nil {
		t.Error("apply success with queued items should produce a command (next apply + refresh)")
	}
}

// TestAIDescribeApplySuccessEmptyQueue verifies that a successful apply with
// an empty queue clears aiDescribeRunning.
func TestAIDescribeApplySuccessEmptyQueue(t *testing.T) {
	m := aiTestModel()
	m.aiLoading["aaa"] = true
	m.aiDescribeRunning = true

	m2, _ := m.Update(aiAppliedMsg{changeID: "aaa", message: "msg-a"})
	m = m2.(Model)
	if m.aiDescribeRunning {
		t.Error("aiDescribeRunning should be false when queue is empty")
	}
	if m.aiLoading["aaa"] {
		t.Error("aiLoading not cleared")
	}
}

// TestAIDescribeApplyError verifies that a failed apply clears aiLoading,
// sets errMsg, and drains the next queue item.
func TestAIDescribeApplyError(t *testing.T) {
	m := aiTestModel()
	m.aiLoading["aaa"] = true
	m.aiDescribeRunning = true
	m.aiDescribeQueue = []aiPendingDescribe{{changeID: "bbb", message: "msg-b"}}

	m2, _ := m.Update(aiAppliedMsg{changeID: "aaa", err: errors.New("describe failed")})
	m = m2.(Model)
	if m.aiLoading["aaa"] {
		t.Error("aiLoading not cleared after apply error")
	}
	if m.errMsg == "" {
		t.Error("errMsg not set after apply error")
	}
	// Queue should be drained for next item.
	if len(m.aiDescribeQueue) != 0 {
		t.Errorf("queue should be empty after drain, got %d", len(m.aiDescribeQueue))
	}
	if !m.aiDescribeRunning {
		t.Error("aiDescribeRunning should be true after draining next item on error")
	}
}

// TestAIDescribeApplyElevation verifies that an elevatable apply error sets
// pendingElev and still drains the queue.
func TestAIDescribeApplyElevation(t *testing.T) {
	m := aiTestModel()
	m.aiLoading["imm"] = true
	m.aiDescribeRunning = true
	m.aiDescribeQueue = []aiPendingDescribe{{changeID: "bbb", message: "msg-b"}}

	m2, _ := m.Update(aiAppliedMsg{
		changeID: "imm",
		err:      errors.New("is immutable"),
		elev: &elevReq{
			flag:   "--ignore-immutable",
			reason: "target is immutable",
			retry:  func() tea.Cmd { return nil },
		},
	})
	m = m2.(Model)
	if m.pendingElev == nil {
		t.Fatal("elevation error did not set pendingElev")
	}
	if m.pendingElev.flag != "--ignore-immutable" {
		t.Errorf("elev flag = %q, want --ignore-immutable", m.pendingElev.flag)
	}
	// Queue should still drain.
	if len(m.aiDescribeQueue) != 0 {
		t.Errorf("queue should be empty after drain, got %d", len(m.aiDescribeQueue))
	}
	if !m.aiDescribeRunning {
		t.Error("aiDescribeRunning should be true after draining next item")
	}
}

// TestAIDescribeStartNextEmptyQueue verifies that startNextAIDescribe clears
// aiDescribeRunning when the queue is empty.
func TestAIDescribeStartNextEmptyQueue(t *testing.T) {
	m := aiTestModel()
	m.aiDescribeRunning = true
	m.aiDescribeQueue = nil

	m2, cmd := m.startNextAIDescribe()
	m = m2
	if m.aiDescribeRunning {
		t.Error("aiDescribeRunning should be false when queue is empty")
	}
	if cmd != nil {
		t.Error("startNextAIDescribe with empty queue should return nil cmd")
	}
}

// TestDiffNewRevision verifies that pressing 'n' in the diff view dispatches
// a create-new command, and that a successful newCreatedMsg switches the diff
// to track the new revision.
func TestDiffNewRevision(t *testing.T) {
	m := Model{
		ready:          true,
		width:          100,
		height:         30,
		view:           viewLog,
		diffOpen:       true,
		diffIsRevision: true,
		diffRev:        "abc12345",
		diffDesc:       "original commit",
		entries: []vcs.LogEntry{
			{ChangeID: "abc12345", CommitID: "deadbeef", Subject: "original commit"},
		},
	}

	// Press 'n' in the diff view — should start busy and return a command.
	m2, cmd := m.Update(keyPress("n"))
	m = m2.(Model)
	if cmd == nil {
		t.Fatal("'n' in diff view did not produce a command")
	}
	if len(m.busy) == 0 {
		t.Fatal("busy stack should have 'creating change…' after 'n'")
	}

	// Simulate newCreatedMsg with a new working-copy entry.
	newEntry := &vcs.LogEntry{
		ChangeID:          "xyz99999",
		ChangeIDPrefixLen: 3,
		CommitID:          "cafebabe",
		Subject:           "",
	}
	m2, _ = m.Update(newCreatedMsg{entry: newEntry})
	m = m2.(Model)

	if m.diffRev != "xyz99999" {
		t.Errorf("diffRev = %q, want xyz99999", m.diffRev)
	}
	if m.diffRevPrefix != 3 {
		t.Errorf("diffRevPrefix = %d, want 3", m.diffRevPrefix)
	}
	if !m.diffLoading {
		t.Error("diffLoading should be true after newCreatedMsg")
	}
	if !m.diffOpen {
		t.Error("diff should remain open after newCreatedMsg")
	}
	if m.diffDesc != "" {
		t.Errorf("diffDesc = %q, want empty for new revision", m.diffDesc)
	}
	if m.diffScrollY != 0 {
		t.Errorf("diffScrollY = %d, want 0", m.diffScrollY)
	}
	if len(m.busy) != 0 {
		t.Error("busy stack should be empty after newCreatedMsg")
	}
	if m.message != "created new change" {
		t.Errorf("message = %q, want 'created new change'", m.message)
	}
}

// TestDiffReopenLoadingFrameNoPanic reproduces the v1.3.0 crash: open a
// massive diff, close it (closing keeps the loaded rows and wrapped-line
// layout on the model), then reopen it. The reopen clears diffRows/diffRaw
// for the loading frame; if the stale diffLayout survived, renderDiffPanel
// trusted it and indexed rows[0] on the now-empty slice — "index out of
// range [0] with length 0" (diffpanel.go r := rows[ri]).
func TestDiffReopenLoadingFrameNoPanic(t *testing.T) {
	m := NewModel()
	m.ready = true
	m.width = 100
	m.height = 30
	m.view = viewLog
	m.entries = []vcs.LogEntry{
		{ChangeID: "aaaa0000", CommitID: "c0ffee01", Subject: "first"},
	}

	// Open the diff (the returned command loads it async; ignored here).
	m2, _ := m.Update(keyCode(tea.KeyEnter))
	m = m2.(Model)
	if !m.diffOpen {
		t.Fatal("enter should open the diff")
	}

	// Simulate a massive diff finishing loading: 50 files x 200 long lines,
	// so the wrapped layout far exceeds one screen.
	var rows []diffRow
	for f := 0; f < 50; f++ {
		rows = append(rows, diffRow{
			kind:       rowFileHeader,
			path:       "src/deeply/nested/package/file" + strconv.Itoa(f) + ".go",
			changeType: "modified",
		})
		rows = append(rows, diffRow{kind: rowHunkHeader, hunkText: "@@ -1,200 +1,200 @@"})
		for l := 0; l < 200; l++ {
			rows = append(rows, diffRow{
				kind:     rowLine,
				lineKind: "addition",
				sign:     "+",
				oldNum:   l + 1,
				newNum:   l + 1,
				spans:    []span{{text: "x := doSomething(with, a, fairly, long, argument, list, here) // padded to wrap"}},
			})
		}
	}
	m2, _ = m.Update(diffLoadedMsg{rev: "aaaa0000", desc: "first", rows: rows, raw: "raw-diff-text"})
	m = m2.(Model)
	if len(m.diffLayout.starts) != len(rows) {
		t.Fatalf("layout not built for loaded diff: starts=%d rows=%d", len(m.diffLayout.starts), len(rows))
	}
	_ = m.View().Content

	// Close: the rows and layout stay cached on the model.
	m2, _ = m.Update(keyPress("q"))
	m = m2.(Model)
	if m.diffOpen {
		t.Fatal("q should close the diff")
	}

	// Reopen: the loading frame renders with empty rows while the new diff is
	// fetched. The stale layout must have been dropped, and rendering the
	// loading frame must not panic.
	m2, _ = m.Update(keyCode(tea.KeyEnter))
	m = m2.(Model)
	if !m.diffOpen || !m.diffLoading {
		t.Fatal("second enter should reopen the diff in loading state")
	}
	if len(m.diffRows) != 0 {
		t.Fatal("reopen should clear diffRows")
	}
	_ = m.View().Content // panics (rows[0] on empty slice) on the v1.3.0 code path
	if len(m.diffLayout.starts) != 0 {
		t.Fatal("reopen should clear the stale diffLayout")
	}
}

// TestDiffNewRevisionError verifies that a failed newCreatedMsg clears the
// busy state and shows the error.
func TestDiffNewRevisionError(t *testing.T) {
	m := Model{
		ready:          true,
		width:          100,
		height:         30,
		view:           viewLog,
		diffOpen:       true,
		diffIsRevision: true,
		diffRev:        "abc12345",
		busy:           []string{"creating change…"},
	}

	m2, _ := m.Update(newCreatedMsg{err: errors.New("jj new failed")})
	m = m2.(Model)

	if len(m.busy) != 0 {
		t.Error("busy stack should be empty after error")
	}
	if m.errMsg != "jj new failed" {
		t.Errorf("errMsg = %q, want 'jj new failed'", m.errMsg)
	}
	if m.diffRev != "abc12345" {
		t.Errorf("diffRev should be unchanged, got %q", m.diffRev)
	}
}

// TestDiffNewRevisionElevation verifies that an elevatable newCreatedMsg sets
// pendingElev instead of showing a bare error.
func TestDiffNewRevisionElevation(t *testing.T) {
	m := Model{
		ready:          true,
		width:          100,
		height:         30,
		view:           viewLog,
		diffOpen:       true,
		diffIsRevision: true,
		diffRev:        "abc12345",
		busy:           []string{"creating change…"},
	}

	m2, _ := m.Update(newCreatedMsg{
		err: errors.New("revision is immutable"),
		elev: &elevReq{
			flag:   "--ignore-immutable",
			reason: "target is immutable",
			retry:  func() tea.Cmd { return nil },
		},
	})
	m = m2.(Model)

	if m.pendingElev == nil {
		t.Fatal("elevation error did not set pendingElev")
	}
	if m.errMsg != "" {
		t.Errorf("errMsg should be empty during elevation prompt, got %q", m.errMsg)
	}
}
