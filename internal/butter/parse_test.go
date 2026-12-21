package butter

import (
	"reflect"
	"testing"

	"gojo/internal/vcs"
)

const sampleLog = `[
  {"change_id": "wzuysvnrkkkkkkkk", "commit_id": "2145ba4b99", "parents": ["5654fa99aa"],
   "author": {"name": "Ada", "email": "ada@example.com"}, "date": "2026-12-17 20:44",
   "description": "second\n\nbody", "bookmarks": ["main"], "remote_bookmarks": ["main@origin"],
   "working_copy": true, "workspaces": ["default"], "published": false,
   "reviews": [{"reviewer": "Grace", "moved": false}, {"reviewer": "Grace", "moved": true}],
   "graph": {"node": "@  ", "body": "│  ", "edges": []}},
  {"change_id": "wzkkkkkkkkkkkkkk", "commit_id": "21aaaaaa00", "parents": ["0000000000"],
   "author": {"name": "", "email": ""}, "date": "2026-12-17 20:40", "description": "",
   "bookmarks": [], "remote_bookmarks": [], "published": true, "reviews": [],
   "graph": {"node": "│ ◆  ", "body": "├─╯  ", "edges": ["│"]}}
]`

func TestParseLog(t *testing.T) {
	commits, err := ParseLog(sampleLog)
	if err != nil {
		t.Fatal(err)
	}
	if commits[0].Description != "second\n\nbody" || commits[0].Parents[0] != "5654fa99aa" {
		t.Fatalf("commit = %+v", commits[0])
	}
	got := LogEntries(commits)
	want := []vcs.LogEntry{
		{
			ChangeID: "wzuysvnr", ChangeIDPrefixLen: 3, CommitID: "2145ba4b", CommitIDPrefixLen: 3,
			Authors: "ada@example.com", Date: "2026-12-17 20:44", Subject: "second",
			Bookmarks: []string{"main", "main@origin"}, Workspaces: []string{"default"},
			IsWorkingCopy: true, Reviewers: []string{"Grace"},
			HeaderPrefix: "@  ", BodyPrefix: "│  ", EdgeLines: []string{},
		},
		{
			ChangeID: "wzkkkkkk", ChangeIDPrefixLen: 3, CommitID: "21aaaaaa", CommitIDPrefixLen: 3,
			Date: "2026-12-17 20:40", Bookmarks: []string{}, IsImmutable: true,
			HeaderPrefix: "│ ◆  ", BodyPrefix: "├─╯  ", EdgeLines: []string{"│"},
		},
	}
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Errorf("entry %d:\n got %+v\nwant %+v", i, got[i], want[i])
		}
	}
	if _, err := ParseLog("Show the commit history"); err == nil {
		t.Fatal("text output parsed as JSON")
	}
}

func TestParseTimeline(t *testing.T) {
	raw := `[
	  {"time_millis": 0, "tz_offset_minutes": 0, "actor": {"type": "person", "name": "Ada", "email": "a@e"},
	   "kind": "prompt", "text": "use [auto-redacted: aws]", "redacted": ["aws"]},
	  {"time_millis": 60000, "tz_offset_minutes": 60, "actor": {"type": "agent", "name": "Builder", "model": "opus"},
	   "kind": "tool", "tool": "bash", "input": "{\"cmd\":\"ls\"}"},
	  {"time_millis": 0, "tz_offset_minutes": 0, "actor": {"type": "agent", "name": "Builder"},
	   "kind": "edit", "files": [{"path": "a.go", "status": "added"}, {"path": "b.go", "status": "deleted"}]}
	]`
	events, err := ParseTimeline(raw)
	if err != nil {
		t.Fatal(err)
	}
	if e := events[0]; e.Index != 0 || e.Actor != "Ada" || e.Date != "1970-01-01 00:00" || e.Redacted[0] != "aws" {
		t.Fatalf("prompt = %+v", e)
	}
	if e := events[1]; e.Actor != "Builder (opus)" || e.Tool != "bash" || e.Text != `{"cmd":"ls"}` || e.Date != "1970-01-01 01:01" {
		t.Fatalf("tool = %+v", e)
	}
	want := []vcs.TimelineFile{{Path: "a.go", Status: vcs.StatusAdded}, {Path: "b.go", Status: vcs.StatusRemoved}}
	if e := events[2]; e.Index != 2 || !reflect.DeepEqual(e.Files, want) {
		t.Fatalf("edit = %+v", e)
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
