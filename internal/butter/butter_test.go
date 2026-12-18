package butter

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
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
	if desc, err := r.Description(parent.ChangeID); err != nil || desc != "first" {
		t.Fatalf("Description = %q, %v", desc, err)
	}
	if id, err := r.CommitID("@"); err != nil || id != wc.CommitID {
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

	if err := r.New(parent.ChangeID); err == nil {
		t.Fatal("New on a commit other than the working copy should fail")
	}
	if err := r.Edit(parent.ChangeID); !errors.Is(err, vcs.ErrUnsupported) {
		t.Fatalf("Edit error = %v, want ErrUnsupported", err)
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
