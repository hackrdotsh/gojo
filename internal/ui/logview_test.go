package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"gojo/internal/vcs"
)

// lineIndex returns the index of the first rendered line containing sub, or -1.
func lineIndex(lines []string, sub string) int {
	for i, l := range lines {
		if strings.Contains(ansi.Strip(l), sub) {
			return i
		}
	}
	return -1
}

// TestRenderLogElidedPlacement locks the graph layout: a graph-only edge line
// (e.g. jj's "~  (elided revisions)") trails the commit it is attached to,
// matching jj's own output where such rows are drawn below a node's text.
func TestRenderLogElidedPlacement(t *testing.T) {
	// Mirrors `jj log -r 'base | D | M | @'`: the elided row sits between D's
	// body and base's header, so parseLog attaches it to D as an edge line.
	entries := []vcs.LogEntry{
		{ChangeID: "topaaaaa", HeaderPrefix: "@  ", BodyPrefix: "│  ", Subject: "top"},
		{ChangeID: "mergeaaa", HeaderPrefix: "○  ", BodyPrefix: "│  ", Subject: "MERGE"},
		{ChangeID: "dddddddd", HeaderPrefix: "○  ", BodyPrefix: "│  ", Subject: "D",
			EdgeLines: []string{"~  (elided revisions)"}},
		{ChangeID: "basebbbb", HeaderPrefix: "○  ", BodyPrefix: "│  ", Subject: "root",
			EdgeLines: []string{"~"}},
	}

	lines := renderLog(80, 20, entries, 0, 0, -1, nil, 0, rebaseView{}, squashView{}, bookmarkDragView{}, -1, -1, "", "")

	dBody := lineIndex(lines, "D")
	elided := lineIndex(lines, "(elided revisions)")
	baseHeader := lineIndex(lines, "basebbbb")

	if dBody < 0 || elided < 0 || baseHeader < 0 {
		t.Fatalf("missing lines: dBody=%d elided=%d baseHeader=%d", dBody, elided, baseHeader)
	}
	// The elided row must fall below D's body and above base's header.
	if !(dBody < elided && elided < baseHeader) {
		t.Errorf("elided row misplaced: dBody=%d elided=%d baseHeader=%d (want dBody < elided < baseHeader)",
			dBody, elided, baseHeader)
	}
}

// TestRenderLogMarkersSurviveClipping verifies that rebase/squash/drag mode
// markers stay at the end of the line — the last text of the row's content —
// and are never clipped, even when authors/bookmarks are wider than the
// terminal.
func TestRenderLogMarkersSurviveClipping(t *testing.T) {
	dest := vcs.LogEntry{
		ChangeID: "destdest", CommitID: "c0ffee01",
		Authors:      strings.Repeat("longauthor", 12), // far wider than the view
		Bookmarks:    []string{"main", strings.Repeat("b", 30)},
		HeaderPrefix: "○  ", BodyPrefix: "│  ", Subject: "dest",
	}
	src := vcs.LogEntry{
		ChangeID: "srccsrcc", CommitID: "c0ffee02",
		HeaderPrefix: "@  ", BodyPrefix: "│  ", Subject: "src",
	}
	entries := []vcs.LogEntry{src, dest}

	plain := func(lines []string) string {
		return ansi.Strip(strings.Join(lines, "\n"))
	}
	// assertAtEnd: the named marker is the last text on its row — the row's
	// visible content ends with it (scrollbar gap/glyph and bg padding
	// aside).
	assertAtEnd := func(lines []string, marker string) {
		t.Helper()
		for _, l := range lines {
			l = ansi.Strip(l)
			if !strings.Contains(l, marker) {
				continue
			}
			l = strings.TrimRight(l, " ")
			l = strings.TrimSuffix(strings.TrimSuffix(l, "┃"), "│") // scrollbar
			l = strings.TrimRight(l, " ")
			if !strings.HasSuffix(l, marker) {
				t.Errorf("row with %q does not end at the marker: %q", marker, l)
			}
			return
		}
		t.Errorf("marker %q not found in view", marker)
	}

	rb := renderLog(40, 10, entries, 0, 0, -1, nil, 0, rebaseView{active: true, source: 0, dest: 1}, squashView{}, bookmarkDragView{}, -1, -1, "", "")
	if got := plain(rb); !strings.Contains(got, "● moving") || !strings.Contains(got, "◀ onto") {
		t.Errorf("rebase markers clipped on a wide row:\n%s", got)
	}
	assertAtEnd(rb, "◀ onto")
	assertAtEnd(rb, "● moving")

	sq := renderLog(40, 10, entries, 0, 0, -1, nil, 0, rebaseView{}, squashView{active: true, source: 0, dest: 1}, bookmarkDragView{}, -1, -1, "", "")
	if got := plain(sq); !strings.Contains(got, "● squashing") || !strings.Contains(got, "◀ into") {
		t.Errorf("squash markers clipped on a wide row:\n%s", got)
	}
	assertAtEnd(sq, "◀ into")

	bd := renderLog(40, 10, entries, 0, 0, -1, nil, 0, rebaseView{}, squashView{}, bookmarkDragView{active: true, name: "main", sourceIdx: 0, destIdx: 1}, -1, -1, "", "")
	if got := plain(bd); !strings.Contains(got, "● dragging main") || !strings.Contains(got, "◀ drop") {
		t.Errorf("bookmark-drag markers clipped on a wide row:\n%s", got)
	}
	assertAtEnd(bd, "◀ drop")

	// With a scrollbar (more entries than fit), the marker still ends the
	// content, with only the bar's gap+glyph following it.
	many := make([]vcs.LogEntry, 0, 20)
	for i := 0; i < 20; i++ {
		many = append(many, dest)
	}
	many[0] = src
	bar := renderLog(40, 10, many, 0, 0, -1, nil, 0, rebaseView{active: true, source: 0, dest: 1}, squashView{}, bookmarkDragView{}, -1, -1, "", "")
	found := false
	for _, l := range bar {
		l = ansi.Strip(l)
		if strings.Contains(l, "◀ onto") {
			found = true
			assertAtEnd([]string{l}, "◀ onto")
		}
	}
	if !found {
		t.Errorf("marker missing with scrollbar: %s", plain(bar))
	}
}

func TestRenderLogWorkspaceLabels(t *testing.T) {
	entries := []vcs.LogEntry{{
		ChangeID: "abcdefgh", CommitID: "12345678", Authors: "me@example.com",
		HeaderPrefix: "@  ", BodyPrefix: "│  ", Subject: "workspace change",
		Workspaces: []string{"default", "feature"},
	}}
	view := ansi.Strip(strings.Join(renderLog(100, 4, entries, 0, 0, -1, nil, 0, rebaseView{}, squashView{}, bookmarkDragView{}, -1, -1, "", ""), "\n"))
	if !strings.Contains(view, "default@") || !strings.Contains(view, "feature@") {
		t.Fatalf("workspace labels missing from log:\n%s", view)
	}
}

func TestDivergentLogRefHit(t *testing.T) {
	entries := []vcs.LogEntry{{
		ChangeID: "abcdefgh", CommitID: "12345678", Authors: "me@example.com",
		HeaderPrefix: "○ ", Date: "2026-09-27", IsDivergent: true,
		Bookmarks: []string{"keep-me"}, Tags: []string{"v2"},
	}}
	lines := renderLog(100, 4, entries, 0, 0, -1, nil, 0, rebaseView{}, squashView{}, bookmarkDragView{}, -1, -1, "", "")
	header := ansi.Strip(lines[1])
	if strings.Count(header, entries[0].CommitID) != 1 {
		t.Fatalf("commit ID should appear once in the divergent badge: %s", header)
	}
	for _, ref := range []struct{ kind, name string }{{"bookmark", "keep-me"}, {"tag", "v2"}} {
		x := runeWidthStr(strings.SplitN(header, ref.name, 2)[0])
		kind, name, idx, ok := refSegmentAt(entries, 0, 0, 1, x, 4)
		if !ok || kind != ref.kind || name != ref.name || idx != 0 {
			t.Fatalf("click on %s: got %s %s %d %v", ref.name, kind, name, idx, ok)
		}
	}
}
