package butter

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gojo/internal/vcs"
)

// testRepo creates a butter repository with an isolated HOME holding a user
// and no filesystem watcher, so the test leaves no daemon behind.
func testRepo(t *testing.T) *Repo {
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
	config := "[user]\nname = \"Test\"\nemail = \"test@example.com\"\n\n[watch]\nenabled = false\n"
	if err := os.WriteFile(filepath.Join(configDir, "butter.toml"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)

	dir := t.TempDir()
	if err := Init(butterPath, dir); err != nil {
		t.Fatal(err)
	}
	return New(butterPath, dir)
}

func writeFile(t *testing.T, r *Repo, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(r.Root(), name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRepoRoundTrip(t *testing.T) {
	r := testRepo(t)

	writeFile(t, r, "a.txt", "hello\n")
	status, err := r.Status()
	if err != nil || len(status) != 1 || status[0] != (vcs.StatusEntry{Path: "a.txt", Status: vcs.StatusAdded}) {
		t.Fatalf("Status = %+v, %v", status, err)
	}
	if err := r.Describe("@", "first\n\nbody"); err != nil {
		t.Fatal(err)
	}
	if err := r.New(""); err != nil {
		t.Fatal(err)
	}
	writeFile(t, r, "a.txt", "hello\nworld\n")
	if err := r.BookmarkSet("main", ""); err != nil {
		t.Fatal(err)
	}

	entries, err := r.Log(0)
	if err != nil || len(entries) != 3 {
		t.Fatalf("Log = %+v, %v", entries, err)
	}
	wc, parent := entries[0], entries[1]
	if !wc.IsWorkingCopy || len(wc.Bookmarks) != 1 || wc.Bookmarks[0] != "main" || wc.Authors != "test@example.com" {
		t.Fatalf("working copy entry = %+v", wc)
	}
	if parent.Subject != "first" || !entries[2].IsImmutable {
		t.Fatalf("history = %+v", entries)
	}
	if desc, err := r.Description(parent.ChangeID); err != nil || desc != "first\n\nbody" {
		t.Fatalf("Description = %q, %v", desc, err)
	}
	if id, err := r.CommitID("@"); err != nil || !strings.HasPrefix(id, wc.CommitID) || len(id) != 64 {
		t.Fatalf("CommitID(@) = %q, %v; want %q", id, err, wc.CommitID)
	}

	diff, err := r.Diff("")
	if err != nil || !strings.Contains(diff, "diff --git a/a.txt b/a.txt\n") || !strings.Contains(diff, "+world") {
		t.Fatalf("Diff = %q, %v", diff, err)
	}
	summary, err := r.DiffSummary(parent.CommitID)
	if err != nil || len(summary) != 1 || summary[0].Status != vcs.StatusAdded {
		t.Fatalf("DiffSummary = %+v, %v", summary, err)
	}

	if err := r.Undo(); err != nil {
		t.Fatal(err)
	}
	if bookmarks, _ := r.BookmarkList(); strings.Contains(bookmarks, "main") {
		t.Fatalf("undo kept the bookmark: %q", bookmarks)
	}
}

func TestRepoWorkspaces(t *testing.T) {
	r := testRepo(t)
	writeFile(t, r, "a.txt", "hello\n")

	if err := r.WorkspaceAdd("~/elsewhere/agent", ""); err != nil {
		t.Fatal(err)
	}
	workspaces, err := r.WorkspaceList()
	if err != nil || len(workspaces) != 2 {
		t.Fatalf("WorkspaceList = %+v, %v", workspaces, err)
	}
	var agent vcs.Workspace
	for _, w := range workspaces {
		if w.Name == "agent" {
			agent = w
		}
	}
	if agent.Root == "" {
		t.Fatalf("agent workspace missing or without a root: %+v", workspaces)
	}

	entries, err := r.Log(0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		if e.ChangeID == agent.ChangeID {
			found = len(e.Workspaces) == 1 && e.Workspaces[0] == "agent"
		}
	}
	if !found {
		t.Fatalf("log doesn't mark the agent workspace: %+v", entries)
	}

	ws := r.AtRoot(agent.Root)
	if wc, err := ws.WorkingCopyEntry(); err != nil || wc.ChangeID != agent.ChangeID {
		t.Fatalf("agent working copy = %+v, %v", wc, err)
	}
	if err := r.WorkspaceForget("agent"); err != nil {
		t.Fatal(err)
	}
}

func TestRepoPushWithoutBookmarks(t *testing.T) {
	r := testRepo(t)
	if err := r.Push(vcs.PushOptions{}); err == nil || !strings.Contains(err.Error(), "no bookmarks") {
		t.Fatalf("Push = %v, want no-bookmarks error", err)
	}
	if err := r.Push(vcs.PushOptions{Tag: "v1"}); !errors.Is(err, vcs.ErrUnsupported) {
		t.Fatalf("tag push = %v, want ErrUnsupported", err)
	}
}

// history builds A ← B ← C (C the working copy) and returns their change IDs.
func history(t *testing.T, r *Repo) (a, b, c string) {
	t.Helper()
	ids := make([]string, 3)
	for i, name := range []string{"A", "B", "C"} {
		if i > 0 {
			if err := r.New(""); err != nil {
				t.Fatal(err)
			}
		}
		writeFile(t, r, name+".txt", name+"\n")
		if err := r.Describe("@", name); err != nil {
			t.Fatal(err)
		}
		wc, err := r.WorkingCopyEntry()
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = wc.ChangeID
	}
	return ids[0], ids[1], ids[2]
}

// subjects lists the log's descriptions, newest first, without the root.
func subjects(t *testing.T, r *Repo) []string {
	t.Helper()
	entries, err := r.Log(0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries[:len(entries)-1] {
		out = append(out, e.Subject)
	}
	return out
}

func summary(t *testing.T, r *Repo, rev string) []string {
	t.Helper()
	changes, err := r.DiffSummary(rev)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, c := range changes {
		paths = append(paths, c.Path)
	}
	return paths
}

func TestRepoRewrites(t *testing.T) {
	t.Run("new and edit", func(t *testing.T) {
		r := testRepo(t)
		a, _, c := history(t, r)
		if err := r.New(a); err != nil {
			t.Fatal(err)
		}
		if wc, _ := r.WorkingCopyEntry(); wc.ChangeID == c || wc.Subject != "" {
			t.Fatalf("New(A) didn't check out a new commit: %+v", wc)
		}
		if err := r.Edit(c); err != nil {
			t.Fatal(err)
		}
		if wc, _ := r.WorkingCopyEntry(); wc.ChangeID != c {
			t.Fatalf("Edit(C) left the working copy at %+v", wc)
		}
	})
	t.Run("abandon", func(t *testing.T) {
		r := testRepo(t)
		_, b, c := history(t, r)
		if err := r.Abandon(b); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(subjects(t, r), ","); got != "C,A" {
			t.Fatalf("after abandon: %s", got)
		}
		if got := summary(t, r, c); len(got) != 1 || got[0] != "C.txt" {
			t.Fatalf("C changes %v after abandoning B", got)
		}
	})
	t.Run("rebase", func(t *testing.T) {
		r := testRepo(t)
		_, b, c := history(t, r)
		if err := r.Rebase("-r", b, "--onto", c); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(subjects(t, r), ","); got != "B,C,A" {
			t.Fatalf("after rebase -r B onto C: %s", got)
		}
		for _, flags := range [][2]string{{"-r", "--insert-after"}, {"-b", "--onto"}} {
			if err := r.Rebase(flags[0], b, flags[1], c); !errors.Is(err, vcs.ErrUnsupported) {
				t.Errorf("Rebase(%s, %s) = %v, want ErrUnsupported", flags[0], flags[1], err)
			}
		}
	})
	t.Run("squash", func(t *testing.T) {
		r := testRepo(t)
		_, b, c := history(t, r)
		cmd, err := r.SquashCommand(c, b)
		if err != nil {
			t.Fatal(err)
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("squash: %v\n%s", err, out)
		}
		if got := summary(t, r, b); strings.Join(got, ",") != "B.txt,C.txt" {
			t.Fatalf("B changes after squash: %v", got)
		}
	})
	t.Run("absorb", func(t *testing.T) {
		r := testRepo(t)
		_, b, _ := history(t, r)
		writeFile(t, r, "B.txt", "B fixed\n")
		if err := r.Absorb(""); err != nil {
			t.Fatal(err)
		}
		diff, err := r.Diff(b)
		if err != nil || !strings.Contains(diff, "+B fixed") {
			t.Fatalf("B diff after absorb = %q, %v", diff, err)
		}
	})
}

func TestRepoDescribeCommand(t *testing.T) {
	r := testRepo(t)
	writeFile(t, r, "a.txt", "a\n")
	if err := r.Describe("@", "Old title\n\nold body"); err != nil {
		t.Fatal(err)
	}
	seen := filepath.Join(t.TempDir(), "seen")
	editor := filepath.Join(t.TempDir(), "editor.sh")
	script := "#!/bin/sh\ncp \"$1\" " + seen + "\nprintf 'New title\\n' > \"$1\"\n"
	if err := os.WriteFile(editor, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BUTTER_EDITOR", editor)

	cmd, err := r.DescribeCommand("@")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("describe: %v\n%s", err, out)
	}
	if shown, _ := os.ReadFile(seen); !strings.Contains(string(shown), "old body") {
		t.Fatalf("editor didn't get the full description: %q", shown)
	}
	if desc, _ := r.Description("@"); desc != "New title" {
		t.Fatalf("description = %q", desc)
	}
}

func TestDetectElevation(t *testing.T) {
	r := New("", "")
	published := "butter abandon x: commit x is published, since a remote's bookmark is on it or a descendant; " +
		"rewriting it would leave the host's copy behind. Pass `--ignore-immutable` to anyway"
	if flag, _ := r.DetectElevation(published); flag != "--ignore-immutable" {
		t.Fatalf("flag = %q", flag)
	}
	if flag, _ := r.DetectElevation("revision \"x\" doesn't match any commit"); flag != "" {
		t.Fatalf("unrelated error elevated with %q", flag)
	}
}

func TestRepoLogGraphAndParents(t *testing.T) {
	r := testRepo(t)
	a, b, c := history(t, r)
	if err := r.New(a); err != nil {
		t.Fatal(err)
	}
	entries, err := r.Log(0)
	if err != nil {
		t.Fatal(err)
	}
	branched := false
	for _, e := range entries {
		branched = branched || strings.Contains(e.BodyPrefix, "╯") ||
			slices.ContainsFunc(e.EdgeLines, func(line string) bool { return strings.Contains(line, "╯") })
	}
	if !branched {
		t.Fatalf("no branch drawn: %+v", entries)
	}
	parent, err := r.ParentCommit(c)
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := r.CommitID(b); parent != want {
		t.Fatalf("ParentCommit(C) = %s, want B %s", parent, want)
	}
}

func TestRepoLogPastButtersDefaultLimit(t *testing.T) {
	r := testRepo(t)
	for i := range 20 {
		writeFile(t, r, "f.txt", strings.Repeat("x", i+1))
		if err := r.New(""); err != nil {
			t.Fatal(err)
		}
	}
	all, err := r.LogRevset("all()", 0)
	if err != nil || len(all) != 22 {
		t.Fatalf("all() listed %d commits, %v; want 20, the working copy, and the root", len(all), err)
	}
	oldest := all[len(all)-2]
	if _, err := r.CommitID(oldest.ChangeID); err != nil {
		t.Fatalf("oldest commit not found: %v", err)
	}
	if entries, _ := r.Log(50); len(entries) != 22 {
		t.Fatalf("Log(50) listed %d commits", len(entries))
	}
}
