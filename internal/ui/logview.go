package ui

import (
	"strings"

	"gojo/internal/vcs"
)

// scrollbarWidth is the number of columns reserved for the scrollbar track.
// Two columns makes the thumb easy to grab with the mouse for click-and-drag
// scrolling.
const scrollbarWidth = 2

func commitLines(e vcs.LogEntry) int { return 2 + len(e.EdgeLines) }

// refreshedEntryIndex preserves the exact version when rows move. Follow a
// rewrite only for an unambiguous change, never a sibling divergent version.
func refreshedEntryIndex(entries []vcs.LogEntry, previous *vcs.LogEntry) int {
	if previous == nil {
		return -1
	}
	for i, e := range entries {
		if e.CommitID != "" && e.CommitID == previous.CommitID {
			return i
		}
	}
	if !previous.IsDivergent && previous.ChangeID != "" {
		found := -1
		for i, e := range entries {
			if e.ChangeID == previous.ChangeID {
				if e.IsDivergent || found >= 0 {
					return -1
				}
				found = i
			}
		}
		return found
	}
	return -1
}

// entryAtLine returns the index of the entry whose content lines contain the
// given absolute line number (0-based). Used to map a scrollbar drag position
// back to a commit index for cursor-driven views like the log.
func entryAtLine(entries []vcs.LogEntry, line int) int {
	if len(entries) == 0 {
		return 0
	}
	cum := 0
	for i := range entries {
		cl := commitLines(entries[i])
		if cum+cl > line {
			return i
		}
		cum += cl
	}
	return len(entries) - 1
}

// rebaseView carries the live rebase-mode selection into log rendering so the
// source (picked-up) and destination (drop target) commits can be marked.
type rebaseView struct {
	active  bool
	source  int // index into entries of the picked-up commit
	dest    int // index into entries of the drop target
	subtree bool
	place   int // index into rebasePlaceLabels
	revert  bool
}

// squashView carries the live squash-mode selection into log rendering so the
// source (the commit being squashed) and destination (the target it folds into)
// can be marked.
type squashView struct {
	active bool
	source int // index into entries of the commit being squashed
	dest   int // index into entries of the squash target
}

// bookmarkDragView carries the live bookmark-drag selection into log rendering
// so the source (the bookmark being dragged) and destination (the drop target)
// can be marked. name is the dragged bookmark; sourceIdx is its origin; destIdx
// is the current drop target (or -1 when the cursor is off any row).
type bookmarkDragView struct {
	active    bool
	name      string
	sourceIdx int
	destIdx   int
}

// logWindow computes the visible [off, end) range of commits for the given
// cursor, prior offset, and available line budget (variable-height commits).
func logWindow(entries []vcs.LogEntry, cursor, offset, availableLines int) (int, int) {
	off := offset
	if cursor < off {
		off = cursor
	}

	end := off
	used := 0
	for end < len(entries) {
		h := commitLines(entries[end])
		if used+h > availableLines && end > off {
			break
		}
		used += h
		end++
	}

	if cursor >= end {
		off = cursor
		end = cursor + 1
		used = commitLines(entries[cursor])
		for off > 0 {
			h := commitLines(entries[off-1])
			if used+h > availableLines {
				break
			}
			used += h
			off--
		}
	}
	return off, end
}

// scrollbarThumb computes the [start, end) range of the scrollbar thumb within
// a track of `trackH` lines, given the total content lines, the first visible
// line offset, and the number of visible lines. Returns (-1, -1) when no
// scrollbar is needed (everything fits).
func scrollbarThumb(total, firstVis, visLines, trackH int) (int, int) {
	if total <= visLines || total <= 0 || trackH <= 0 {
		return -1, -1
	}
	thumb := trackH * visLines / total
	if thumb < 1 {
		thumb = 1
	}
	maxStart := trackH - thumb
	start := maxStart * firstVis / max(1, total-visLines)
	return start, start + thumb
}

// renderLog produces up to height lines for the commit log. The content area
// gets a subtle panel background, and a scrollbar indicator on the right edge
// shows position when the log overflows.
func renderLog(width, height int, entries []vcs.LogEntry, cursor, offset, edgeCursor int, aiLoading map[string]bool, spinnerFrame int, rb rebaseView, sq squashView, bd bookmarkDragView, hoverIdx, hoverEdgeIdx int, hoverRefName, hoverRefKind string) []string {
	if len(entries) == 0 {
		return padLines([]string{bgRow(width, colPanel, seg{text: "  no revisions found", fg: colTextMuted})}, height, width)
	}

	focus := cursor
	if rb.active {
		focus = rb.dest
	}
	if sq.active {
		focus = sq.dest
	}

	availableLines := height - 1 // top padding
	off, end := logWindow(entries, focus, offset, availableLines)

	// Compute total and visible line counts for scrollbar proportioning
	// (commits have variable height — 2 + edge lines each). Also compute
	// the line offset of the first visible entry so the thumb position
	// reflects scroll position accurately.
	var totalLines, visLines, firstVisLine int
	for i := range entries {
		cl := commitLines(entries[i])
		if i < off {
			firstVisLine += cl
		}
		if i >= off && i < end {
			visLines += cl
		}
		totalLines += cl
	}

	// Scrollbar: reserve columns on the right when content overflows.
	scrollW := width
	thumbStart, thumbEnd := scrollbarThumb(totalLines, firstVisLine, visLines, availableLines)
	hasBar := thumbStart >= 0
	if hasBar {
		scrollW -= scrollbarWidth
	}

	var lines []string
	lines = append(lines, blankRow(width, colPanel)) // top padding

	contentLine := 0 // 0-based line index within the content area (below top padding)

	for i := off; i < end; i++ {
		e := entries[i]
		highlighted := i == focus
		hovered := i == hoverIdx && !highlighted && hoverEdgeIdx < 0
		// When the edge cursor is active, the entry's header/body lose their
		// highlight and the selected edge line gets it instead.
		edgeHighlighted := highlighted && edgeCursor >= 0 && edgeCursor < len(e.EdgeLines)
		var bg terminalColor = colPanel
		if edgeHighlighted {
			bg = colPanel
		} else if highlighted {
			bg = colElement
		} else if hovered {
			bg = colHover
		}

		// Header line.
		var hs []seg
		hs = append(hs, seg{text: " ", bg: bg})
		hs = append(hs, seg{text: e.HeaderPrefix, fg: colGraph, bg: bg})
		hs = append(hs, seg{text: " ", bg: bg})
		if e.ChangeIDPrefixLen > 0 && e.ChangeIDPrefixLen < len(e.ChangeID) {
			hs = append(hs, seg{text: e.ChangeID[:e.ChangeIDPrefixLen], fg: colMagenta, bold: true, bg: bg})
			hs = append(hs, seg{text: e.ChangeID[e.ChangeIDPrefixLen:], fg: colTextMuted, bg: bg})
		} else {
			hs = append(hs, seg{text: e.ChangeID, fg: colMagenta, bold: true, bg: bg})
		}
		hs = append(hs, seg{text: " ", bg: bg})
		hs = append(hs, seg{text: e.Authors, fg: colBlue, bg: bg})
		hs = append(hs, seg{text: " ", bg: bg})
		hs = append(hs, seg{text: e.Date, fg: colTextMuted, bg: bg})
		if !e.IsDivergent { // divergent versions show the ID in the pinned badge below
			hs = append(hs, seg{text: " ", bg: bg})
			hs = append(hs, seg{text: e.CommitID, fg: colTextMuted, bg: bg})
		}
		for _, workspace := range e.Workspaces {
			hs = append(hs, seg{text: " ", bg: bg})
			hs = append(hs, seg{text: expandTabs(workspace) + "@", fg: colCyan, bold: true, bg: bg})
		}
		for _, bm := range e.Bookmarks {
			hs = append(hs, seg{text: " ", bg: bg})
			dragging := bd.active && i == bd.sourceIdx && bm == bd.name
			hovered := hoverRefKind == "bookmark" && hoverRefName == bm
			hs = append(hs, seg{text: expandTabs(bm), fg: colGreen, bold: true, underline: dragging || hovered, bg: bg})
		}
		for _, tg := range e.Tags {
			hs = append(hs, seg{text: " ", bg: bg})
			hovered := hoverRefKind == "tag" && hoverRefName == tg
			hs = append(hs, seg{text: expandTabs(tg), fg: colTeal, bold: true, underline: hovered, bg: bg})
		}
		if e.HasConflict {
			hs = append(hs, seg{text: " ", bg: bg})
			hs = append(hs, seg{text: "⚡ conflict", fg: colRed, bold: true, bg: bg})
		}
		if len(e.Reviewers) > 0 {
			hs = append(hs, seg{text: " ", bg: bg})
			hs = append(hs, seg{text: "✓ " + expandTabs(strings.Join(e.Reviewers, ", ")), fg: colGreen, bg: bg})
		}
		// Mode markers (rebase/squash/drag source & destination) render at the
		// end of the row, after all metadata — and are never clipped by long
		// authors/bookmarks ahead of them.
		var ms []seg
		if e.IsDivergent {
			ms = append(ms, seg{text: "divergent " + e.CommitID, fg: colRed, bold: true, bg: bg})
		}
		if bd.active && i == bd.sourceIdx {
			ms = append(ms, seg{text: "● dragging " + bd.name, fg: colMagenta, bold: true, bg: bg})
		}
		if bd.active && i == bd.destIdx {
			ms = append(ms, seg{text: "◀ drop", fg: colYellow, bold: true, bg: bg})
		}
		if rb.active && i == rb.source {
			tag := "● moving"
			if rb.subtree {
				tag = "● moving +descendants"
			}
			if rb.revert {
				tag = "● reverting"
			}
			ms = append(ms, seg{text: tag, fg: colMagenta, bold: true, bg: bg})
		}
		if rb.active && i == rb.dest {
			ms = append(ms, seg{text: "◀ " + rebasePlaceLabels[rb.place], fg: colYellow, bold: true, bg: bg})
		}
		if sq.active && i == sq.source {
			ms = append(ms, seg{text: "● squashing", fg: colMagenta, bold: true, bg: bg})
		}
		if sq.active && i == sq.dest {
			ms = append(ms, seg{text: "◀ into", fg: colYellow, bold: true, bg: bg})
		}
		hs = appendMarkers(hs, ms, scrollW, bg)
		lines = append(lines, renderRowWithBar(scrollW, width, bg, hasBar, contentLine, thumbStart, thumbEnd, hs))
		contentLine++

		// Body line.
		var bs []seg
		bs = append(bs, seg{text: " ", bg: bg})
		bs = append(bs, seg{text: e.BodyPrefix, fg: colGraph, bg: bg})
		bs = append(bs, seg{text: " ", bg: bg})
		if aiLoading[e.ChangeID] {
			frame := spinnerFrames[spinnerFrame%len(spinnerFrames)]
			bs = append(bs, seg{text: frame + " generating…", fg: colMagenta, bold: true, bg: bg})
		} else {
			subject := e.Subject
			if subject == "" {
				subject = "(no description set)"
			}
			subject = expandTabs(subject)
			switch {
			case e.IsWorkingCopy:
				bs = append(bs, seg{text: subject, fg: colYellow, bold: true, bg: bg})
			case e.IsImmutable:
				bs = append(bs, seg{text: subject, fg: colTextMuted, faint: true, bg: bg})
			default:
				bs = append(bs, seg{text: subject, fg: colText, bg: bg})
			}
		}
		lines = append(lines, renderRowWithBar(scrollW, width, bg, hasBar, contentLine, thumbStart, thumbEnd, bs))
		contentLine++

		// Graph-only edge lines (merge connectors, elided "~" rows) use the
		// panel background, except when the edge cursor or hover highlights one.
		edgeHovered := i == hoverIdx && hoverEdgeIdx >= 0
		for ei, edge := range e.EdgeLines {
			edgeBg := colPanel
			edgeFg := colGraph
			edgeBold := false
			if edgeHighlighted && ei == edgeCursor {
				edgeBg = colElement
				edgeFg = colText
				edgeBold = true
			} else if edgeHovered && ei == hoverEdgeIdx {
				edgeBg = colHover
			}
			lines = append(lines, renderRowWithBar(scrollW, width, edgeBg, hasBar, contentLine, thumbStart, thumbEnd, []seg{{text: " ", bg: edgeBg}, {text: edge, fg: edgeFg, bold: edgeBold, bg: edgeBg}}))
			contentLine++
		}
	}

	return padLines(lines, height, width)
}

// appendMarkers appends mode-indicator segs (rebase/squash/drag badges) at
// the end of the content. Markers always win over trailing metadata: if the
// row is too narrow to hold everything, segments are dropped from the tail of
// hs until the markers fit — they must never be clipped off-screen.
func appendMarkers(hs []seg, markers []seg, scrollW int, bg terminalColor) []seg {
	if len(markers) == 0 {
		return hs
	}
	markerW := 1 // separating space
	for _, s := range markers {
		markerW += segTextWidth(s.text)
	}
	width := func() int {
		w := 0
		for _, s := range hs {
			w += segTextWidth(s.text)
		}
		return w
	}
	// Never sacrifice the leading segments (graph prefix + change ID);
	// anything past those is decorative and may be dropped.
	for width()+markerW > scrollW && len(hs) > 4 {
		hs = hs[:len(hs)-1]
	}
	hs = append(hs, seg{text: " ", bg: bg})
	return append(hs, markers...)
}

// renderRowWithBar renders a content row to scrollW columns, then appends a
// scrollbar track (scrollbarWidth columns) to fill the full width. lineIdx is
// the 0-based index within the content area (excluding top padding), used to
// determine thumb position.
func renderRowWithBar(scrollW, fullW int, bg terminalColor, hasBar bool, lineIdx, thumbStart, thumbEnd int, segs []seg) string {
	if !hasBar {
		return bgRow(fullW, bg, segs...)
	}
	for i := range segs {
		if segs[i].bg == nil {
			segs[i].bg = bg
		}
	}
	var b strings.Builder
	w := 0
	for _, s := range segs {
		styleFor(s).apply(&b, s.text)
		if w <= scrollW {
			w += segTextWidth(s.text)
		}
	}
	if w < scrollW {
		if bg != nil {
			bgStyler(bg).apply(&b, strings.Repeat(" ", scrollW-w))
		} else {
			b.WriteString(strings.Repeat(" ", scrollW-w))
		}
	} else if w > scrollW {
		// Overflow: clip the content, then append the bar. The final clip is
		// a safety net against reservation/visibility width mismatches —
		// overflowing the terminal width wraps and scrambles the screen.
		row := clip(b.String(), scrollW)
		return clip(row+scrollbarSegs(bg, lineIdx, thumbStart, thumbEnd), fullW)
	}
	// Scrollbar columns: a 1-column gap + the bar glyph.
	b.WriteString(scrollbarSegs(bg, lineIdx, thumbStart, thumbEnd))
	return clip(b.String(), fullW)
}

// scrollbarSegs renders the scrollbarWidth-wide track cell for one row: the
// thumb glyph where the thumb covers the row, the track glyph elsewhere.
func scrollbarSegs(bg terminalColor, lineIdx, thumbStart, thumbEnd int) string {
	if lineIdx >= thumbStart && lineIdx < thumbEnd {
		return renderSegs([]seg{{text: " ", bg: bg}, {text: "┃", fg: colBorderActive, bg: bg}})
	}
	return renderSegs([]seg{{text: " ", bg: bg}, {text: "│", fg: colBorderSubtle, bg: bg}})
}

// renderRowWithBarFromString appends the scrollbar track to a pre-rendered
// row. Callers must pass rows that are exactly scrollW cells wide (all the
// row builders pad to their width via bgRow, which also clips any overflow) —
// that makes the two ANSI width scans the old implementation did per row
// unnecessary. The composition must never exceed fullW cells: overflowing the
// terminal soft-wraps the line and scrambles the screen, so a defensive clip
// guards the (already consistent) cases.
func renderRowWithBarFromString(scrollW, fullW int, bg terminalColor, hasBar bool, lineIdx, thumbStart, thumbEnd int, row string) string {
	if !hasBar {
		if scrollW < fullW {
			return clip(row, fullW)
		}
		return row
	}
	if scrollW+scrollbarWidth > fullW {
		// Defensive: reservation/visibility mismatch.
		w := fullW - scrollbarWidth
		if w < 0 {
			w = 0
		}
		return clip(row, w) + scrollbarSegs(bg, lineIdx, thumbStart, thumbEnd)
	}
	return row + scrollbarSegs(bg, lineIdx, thumbStart, thumbEnd)
}

// padLines pads (or truncates) a slice to exactly n lines. Padding rows are
// filled with colPanel so no transparent gaps show through.
func padLines(lines []string, n, width int) []string {
	for len(lines) < n {
		lines = append(lines, blankRow(width, colPanel))
	}
	if len(lines) > n {
		lines = lines[:n]
	}
	return lines
}
