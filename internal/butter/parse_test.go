package butter

import (
	"reflect"
	"testing"

	"gojo/internal/vcs"
)

const sampleLog = `@  wzuysvnr 2145ba4b Ada Lovelace <ada@example.com> 2026-12-17 20:44 main main@origin
│  (empty) second (reviewed by Grace)
○  wzkkkkkk 21aaaaaa (no author) 2026-12-17 20:40
│  (no description)
○  osskrlwz 5654fa99 <bot@example.com> (invalid time)
│  first | with a pipe
◆  zzzzzzzz 00000000 root
`

func TestParseLog(t *testing.T) {
	got := ParseLog(sampleLog)
	want := []vcs.LogEntry{
		{
			ChangeID: "wzuysvnr", ChangeIDPrefixLen: 3, CommitID: "2145ba4b", CommitIDPrefixLen: 3,
			Authors: "ada@example.com", Date: "2026-12-17 20:44", Subject: "second (reviewed by Grace)",
			Bookmarks: []string{"main", "main@origin"}, IsWorkingCopy: true,
			HeaderPrefix: "@  ", BodyPrefix: "│  ",
		},
		{
			ChangeID: "wzkkkkkk", ChangeIDPrefixLen: 3, CommitID: "21aaaaaa", CommitIDPrefixLen: 3,
			Date: "2026-12-17 20:40", HeaderPrefix: "○  ", BodyPrefix: "│  ",
		},
		{
			ChangeID: "osskrlwz", ChangeIDPrefixLen: 1, CommitID: "5654fa99", CommitIDPrefixLen: 1,
			Authors: "bot@example.com", Date: "(invalid time)", Subject: "first | with a pipe",
			HeaderPrefix: "○  ", BodyPrefix: "│  ",
		},
		{
			ChangeID: "zzzzzzzz", ChangeIDPrefixLen: 1, CommitID: "00000000", CommitIDPrefixLen: 1,
			IsImmutable: true, HeaderPrefix: "◆  ", BodyPrefix: "│  ",
		},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d entries, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Errorf("entry %d:\n got %+v\nwant %+v", i, got[i], want[i])
		}
	}
}

func TestParseChanges(t *testing.T) {
	raw := "Working copy changes:\nM a.txt\nD dir/b go.txt\nA c.txt\nWorking copy  (@) : wzuysvnr 2145ba4b second\n"
	got := ParseChanges(raw)
	want := []vcs.StatusEntry{
		{Path: "a.txt", Status: vcs.StatusModified},
		{Path: "dir/b go.txt", Status: vcs.StatusRemoved},
		{Path: "c.txt", Status: vcs.StatusAdded},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if got := ParseChanges("The working copy has no changes.\n"); len(got) != 0 {
		t.Fatalf("clean status parsed as %+v", got)
	}
}

func TestParseWorkspaces(t *testing.T) {
	raw := "  agent 1: rpoxwqws 8815f2f6 (empty) (no description)\n    agent: Builder, claude\n@ default: wzuysvnr b90789fb second\n"
	got := ParseWorkspaces(raw)
	want := []vcs.Workspace{
		{Name: "agent 1", ChangeID: "rpoxwqws", CommitID: "8815f2f6"},
		{Name: "default", ChangeID: "wzuysvnr", CommitID: "b90789fb"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestParseLocalBookmarks(t *testing.T) {
	raw := "feature: kxlmnopq 1a2b3c4d Fix\nmain: wzuysvnr 2145ba4b second\nmain@origin: wzuysvnr 2145ba4b second\n"
	if got := ParseLocalBookmarks(raw); !reflect.DeepEqual(got, []string{"feature", "main"}) {
		t.Fatalf("got %v", got)
	}
}

func TestDiffToGit(t *testing.T) {
	raw := `diff a.txt
--- a/a.txt
+++ b/a.txt
@@ -1 +1,2 @@
 hello
+diff not a header
diff run.sh
changed from file to executable file
diff gone.txt
deleted file
--- a/gone.txt
+++ /dev/null
@@ -1 +0,0 @@
-new line
diff logo.png
new file
Binary file logo.png differs`
	want := `diff --git a/a.txt b/a.txt
--- a/a.txt
+++ b/a.txt
@@ -1 +1,2 @@
 hello
+diff not a header
diff --git a/run.sh b/run.sh
old mode 100644
new mode 100755
diff --git a/gone.txt b/gone.txt
deleted file mode 100644
--- a/gone.txt
+++ /dev/null
@@ -1 +0,0 @@
-new line
diff --git a/logo.png b/logo.png
new file mode 100644
Binary files a/logo.png and b/logo.png differ`
	if got := DiffToGit(raw); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}
