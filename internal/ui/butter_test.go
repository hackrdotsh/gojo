package ui

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"gojo/internal/config"
	"gojo/internal/vcs"
)

// butterUITestRepo boots gojo on a real butter repository holding a described
// commit, a working-copy edit, and a second workspace. HOME is isolated and
// butter's filesystem watcher is off, so no daemon outlives the test.
func butterUITestRepo(t *testing.T) Model {
	t.Helper()
	butterPath, err := exec.LookPath("butter")
	if err != nil {
		t.Skip("butter not in PATH")
	}
	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "butter")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	settings := "[user]\nname = \"Test\"\nemail = \"test@example.com\"\n\n[watch]\nenabled = false\n"
	if err := os.WriteFile(filepath.Join(configDir, "butter.toml"), []byte(settings), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)

	repoDir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(butterPath, args...)
		cmd.Dir = repoDir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("butter %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repoDir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run("init", repoDir)
	write("greeting.txt", "hello\n")
	run("describe", "-m", "Add greeting")
	run("new")
	// Adding a workspace finishes the current commit, so edit afterwards.
	run("workspace", "add", "agent")
	write("greeting.txt", "hello\nworld\n")

	m := NewModel()
	m = step(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	return step(t, m, bootMsg{cfg: config.Config{ButterPath: butterPath, Backend: vcs.Butter, RepoRoot: repoDir}})
}

func TestButterEndToEnd(t *testing.T) {
	m := butterUITestRepo(t)
	if m.errMsg != "" {
		t.Fatalf("boot error: %s", m.errMsg)
	}
	if m.runner.Backend() != vcs.Butter {
		t.Fatalf("backend = %s, want butter", m.runner.Backend())
	}

	var described *vcs.LogEntry
	agentMarked := false
	for i, e := range m.entries {
		if e.Subject == "Add greeting" {
			described = &m.entries[i]
		}
		for _, w := range e.Workspaces {
			agentMarked = agentMarked || w == "agent"
		}
	}
	if described == nil || !agentMarked {
		t.Fatalf("log missing the described commit or the agent workspace: %+v", m.entries)
	}
	plain := stripView(m)
	for _, want := range []string{"◆ gojo butter", "Add greeting", "agent"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("log view missing %q:\n%s", want, plain)
		}
	}

	// The working copy's diff renders through the git-format parser.
	var wc *vcs.LogEntry
	for i := range m.entries {
		if m.entries[i].IsWorkingCopy {
			wc = &m.entries[i]
		}
	}
	if wc == nil {
		t.Fatalf("no working copy in the log: %+v", m.entries)
	}
	next, cmd := m.openEntryDiff(*wc)
	m = next.(Model)
	next, _ = m.Update(cmd())
	m = next.(Model)
	if m.errMsg != "" {
		t.Fatalf("diff error: %s", m.errMsg)
	}
	plain = stripView(m)
	if !strings.Contains(plain, "greeting.txt") || !strings.Contains(plain, "world") {
		t.Fatalf("diff view missing the change:\n%s", plain)
	}
}

func TestButterWorkspacePromptAsksForName(t *testing.T) {
	m := butterUITestRepo(t)
	m.workspaceOpen = true
	m.workspaceAction = actAdd
	if plain := stripView(m); !strings.Contains(plain, "[workspace add] name:") {
		t.Fatalf("prompt should ask for a name:\n%s", plain)
	}
}

// TestButterAbandonFromLog drives the log's abandon key against real butter:
// a refusal shows as an error, and a clean abandon drops the commit.
func TestButterAbandonFromLog(t *testing.T) {
	m := butterUITestRepo(t)
	target := -1
	for i, e := range m.entries {
		if e.Subject == "Add greeting" {
			target = i
		}
	}
	if target < 0 {
		t.Fatalf("no described commit: %+v", m.entries)
	}
	m.cursor = target

	abandon := func() {
		t.Helper()
		next, cmd := m.Update(keyPress(m.keys.primary(ctxLog, actAbandon)))
		m = drainBatch(t, next.(Model), cmd)
	}

	// The working copy edits greeting.txt, which the commit adds, so butter
	// refuses rather than record a conflict; the refusal reaches the user.
	abandon()
	if !strings.Contains(m.errMsg, "would conflict") {
		t.Fatalf("errMsg = %q, want butter's conflict refusal", m.errMsg)
	}

	greeting := filepath.Join(m.cfg.RepoRoot, "greeting.txt")
	if err := os.WriteFile(greeting, []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// butter never moves another workspace's working copy, so the agent
	// workspace would keep the old commit visible.
	if err := m.runner.WorkspaceForget("agent"); err != nil {
		t.Fatal(err)
	}
	m.errMsg = ""
	abandon()
	if m.errMsg != "" {
		t.Fatalf("abandon error: %s", m.errMsg)
	}
	for _, e := range m.entries {
		if e.Subject == "Add greeting" {
			t.Fatalf("abandoned commit still listed: %+v", m.entries)
		}
	}
}

// drainBatch runs cmd and every command nested in its batches, feeding the
// results back through step. Spinner ticks are skipped.
func drainBatch(t *testing.T, m Model, cmd tea.Cmd) Model {
	t.Helper()
	if cmd == nil {
		return m
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		for _, c := range msg {
			m = drainBatch(t, m, c)
		}
	case spinnerTickMsg, nil:
	default:
		m = step(t, m, msg)
	}
	return m
}

func TestButterTimelineView(t *testing.T) {
	m := butterUITestRepo(t)
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(m.cfg.ButterPath, args...)
		cmd.Dir = m.cfg.RepoRoot
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("butter %v: %v\n%s", args, err, out)
		}
	}
	run("note", "Fixed the parser")
	run("note", "key AKIAIOSFODNN7EXAMPLQ in env")
	m = step(t, m, refreshMsgFor(t, m))

	for i, e := range m.entries {
		if e.IsWorkingCopy {
			m.cursor = i
		}
	}
	next, cmd := m.Update(keyPress(m.keys.primary(ctxLog, actTimeline)))
	m = drainBatch(t, next.(Model), cmd)
	if !m.timeline.open || m.errMsg != "" {
		t.Fatalf("timeline open=%v err=%q", m.timeline.open, m.errMsg)
	}
	plain := stripView(m)
	for _, want := range []string{"Fixed the parser", "summary", "[auto-redacted: aws-access-token]"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("timeline missing %q:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "AKIAIOSFODNN7EXAMPLQ") {
		t.Fatal("timeline shows the secret")
	}

	m.timelineMove(len(m.timeline.events) - 1)
	e := m.timelineSelected()
	if len(e.Redacted) != 1 || !strings.Contains(stripView(m), "1 redacted (aws-access-token)") {
		t.Fatalf("selected = %+v\n%s", e, stripView(m))
	}
	timelines := m.runner.(vcs.Timelines)
	unredact := timelines.UnredactCommand(m.timeline.rev, e.Index, e.Redacted[0])
	if got := strings.Join(unredact.Args[1:], " "); got != "unredact -r "+m.timeline.rev+" 2 aws-access-token" {
		t.Fatalf("unredact args = %q", got)
	}
	if got := strings.Join(timelines.RedactCommand(m.timeline.rev, 1).Args[1:], " "); got != "redact -r "+m.timeline.rev+" 1" {
		t.Fatalf("redact args = %q", got)
	}

	next, _ = m.Update(keyPress(m.keys.primary(ctxTimeline, actClose)))
	if next.(Model).timeline.open {
		t.Fatal("close key left the timeline open")
	}
}

// refreshMsgFor reloads m's log, as the poll loop would.
func refreshMsgFor(t *testing.T, m Model) tea.Msg {
	t.Helper()
	return m.refreshCmd()()
}

func TestReviewBadgeAndJJFallback(t *testing.T) {
	m := mouseTestModel()
	m.entries[1].Reviewers = []string{"Grace"}
	if plain := stripView(m); !strings.Contains(plain, "✓ Grace") {
		t.Fatalf("log missing the review badge:\n%s", plain)
	}
	for _, action := range []string{actReview, actTimeline} {
		next, _ := m.Update(keyPress(m.keys.primary(ctxLog, action)))
		got := next.(Model)
		if got.timeline.open || !strings.Contains(got.errMsg, "jj repositories don't have") {
			t.Fatalf("%s in jj: timeline=%v err=%q", action, got.timeline.open, got.errMsg)
		}
	}
}

func TestButterReviewCommand(t *testing.T) {
	m := butterUITestRepo(t)
	cmd := m.runner.(vcs.Reviewer).ReviewCommand("abc123")
	if got := strings.Join(cmd.Args[1:], " "); got != "review abc123" || cmd.Dir != m.cfg.RepoRoot {
		t.Fatalf("review command = %q in %s", got, cmd.Dir)
	}
}
