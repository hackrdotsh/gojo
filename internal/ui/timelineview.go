package ui

// The timeline view (butter): the prompts, replies, tool calls, and edits
// behind a change, with the selected event's full text below the list.
// Redacting and unredacting sign as a reviewer, so they run with the
// terminal attached and reload the timeline afterwards.

import (
	"errors"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"gojo/internal/vcs"
)

type timelineState struct {
	open   bool
	rev    string // commit ID the timeline was loaded for
	label  string // change ID shown in the title
	events []vcs.TimelineEvent
	cursor int
	offset int
}

type timelineLoadedMsg struct {
	rev    string
	events []vcs.TimelineEvent
	err    error
}

// timelineSignedMsg reports a redact or unredact that ran in the terminal.
type timelineSignedMsg struct {
	message string
	err     error
}

type reviewFinishedMsg struct {
	changeID string
	err      error
}

// backendLacks reports that the repository's backend has no reviews or
// timelines, as in jj repositories.
func (m Model) backendLacks(what string) error {
	return fmt.Errorf("%s repositories don't have %s", m.runner.Backend(), what)
}

// reviewCmd signs a review of e with the terminal attached.
func (m Model) reviewCmd(e vcs.LogEntry) (Model, tea.Cmd) {
	reviewer, ok := m.runner.(vcs.Reviewer)
	if !ok {
		m.errMsg = m.backendLacks("reviews").Error()
		return m, nil
	}
	changeID := e.ChangeID
	return m, tea.ExecProcess(reviewer.ReviewCommand(e.CommitID), func(err error) tea.Msg {
		return reviewFinishedMsg{changeID: changeID, err: err}
	})
}

func (m Model) openTimeline(e vcs.LogEntry) (Model, tea.Cmd) {
	if _, ok := m.runner.(vcs.Timelines); !ok {
		m.errMsg = m.backendLacks("timelines").Error()
		return m, nil
	}
	m.timeline = timelineState{open: true, rev: e.CommitID, label: e.ChangeID}
	m.errMsg = ""
	m, tick := m.startBusy("loading timeline…")
	return m, tea.Batch(tick, m.loadTimelineCmd())
}

func (m Model) loadTimelineCmd() tea.Cmd {
	timelines, _ := m.runner.(vcs.Timelines)
	rev := m.timeline.rev
	return func() tea.Msg {
		if timelines == nil {
			return timelineLoadedMsg{rev: rev, err: errors.New("timelines unavailable")}
		}
		events, err := timelines.Timeline(rev)
		return timelineLoadedMsg{rev: rev, events: events, err: err}
	}
}

func (m Model) handleTimelineLoaded(msg timelineLoadedMsg) (Model, tea.Cmd) {
	m.popBusy()
	if !m.timeline.open || msg.rev != m.timeline.rev {
		return m, nil
	}
	if msg.err != nil {
		m.timeline.open = false
		m.errMsg = msg.err.Error()
		return m, nil
	}
	m.timeline.events = msg.events
	m.timelineMove(m.timeline.cursor)
	return m, nil
}

func (m Model) handleTimelineSigned(msg timelineSignedMsg) (Model, tea.Cmd) {
	if msg.err != nil {
		m.errMsg = msg.err.Error()
	} else {
		m.message = msg.message
	}
	if !m.timeline.open {
		return m, nil
	}
	m, tick := m.startBusy("loading timeline…")
	return m, tea.Batch(tick, m.loadTimelineCmd())
}

func (m Model) timelineSelected() *vcs.TimelineEvent {
	if m.timeline.cursor < 0 || m.timeline.cursor >= len(m.timeline.events) {
		return nil
	}
	return &m.timeline.events[m.timeline.cursor]
}

// timelineListHeight is the list's share of the content area: half, below
// the title bar, with the rest for the separator and the selected event.
func (m Model) timelineListHeight() int {
	return max(1, (m.contentHeight()-2)/2)
}

func (m *Model) timelineMove(idx int) {
	t := &m.timeline
	idx = min(max(idx, 0), max(0, len(t.events)-1))
	t.cursor = idx
	listH := m.timelineListHeight()
	if t.cursor < t.offset {
		t.offset = t.cursor
	}
	if t.cursor >= t.offset+listH {
		t.offset = t.cursor - listH + 1
	}
	t.offset = min(max(0, t.offset), max(0, len(t.events)-listH))
}

func (m Model) handleTimelineKey(k string) (Model, tea.Cmd) {
	t := m.timeline
	switch m.keys.resolve(ctxTimeline, k) {
	case actClose:
		m.timeline.open = false
	case actUp:
		m.timelineMove(t.cursor - 1)
	case actDown:
		m.timelineMove(t.cursor + 1)
	case actTop:
		m.timelineMove(0)
	case actBottom:
		m.timelineMove(len(t.events) - 1)
	case actPageUp:
		m.timelineMove(t.cursor - m.timelineListHeight())
	case actPageDown:
		m.timelineMove(t.cursor + m.timelineListHeight())
	case actRedact:
		return m.signTimelineEvent(false)
	case actUnredact:
		return m.signTimelineEvent(true)
	}
	return m, nil
}

// signTimelineEvent redacts the selected event, or shows its first redacted
// finding, as a reviewer.
func (m Model) signTimelineEvent(unredact bool) (Model, tea.Cmd) {
	timelines, ok := m.runner.(vcs.Timelines)
	e := m.timelineSelected()
	if !ok || e == nil {
		return m, nil
	}
	rev, index := m.timeline.rev, e.Index
	if !unredact {
		if e.RemovedBy != "" {
			m.errMsg = fmt.Sprintf("event #%d's text is already removed", index)
			return m, nil
		}
		return m, tea.ExecProcess(timelines.RedactCommand(rev, index), func(err error) tea.Msg {
			return timelineSignedMsg{message: fmt.Sprintf("removed event #%d's text", index), err: err}
		})
	}
	if len(e.Redacted) == 0 {
		m.errMsg = fmt.Sprintf("event #%d has nothing redacted", index)
		return m, nil
	}
	rule := e.Redacted[0]
	return m, tea.ExecProcess(timelines.UnredactCommand(rev, index, rule), func(err error) tea.Msg {
		return timelineSignedMsg{message: fmt.Sprintf("showing the %s finding in event #%d", rule, index), err: err}
	})
}

func timelineKindColor(kind string) terminalColor {
	switch kind {
	case "prompt":
		return colBlue
	case "reply":
		return colGreen
	case "tool":
		return colCyan
	case "edit":
		return colYellow
	case "redaction", "unredaction":
		return colRed
	default:
		return colPurple
	}
}

// timelineSummary is an event's one-line preview in the list.
func timelineSummary(e vcs.TimelineEvent) string {
	switch {
	case e.Kind == "edit":
		paths := make([]string, len(e.Files))
		for i, f := range e.Files {
			paths[i] = f.Path
		}
		return strings.Join(paths, ", ")
	case e.Kind == "tool":
		first, _, _ := strings.Cut(e.Text, "\n")
		return e.Tool + " " + first
	default:
		first, _, _ := strings.Cut(e.Text, "\n")
		return first
	}
}

// renderTimeline produces exactly height lines: title bar, event list,
// separator, and the selected event's full text.
func (m Model) renderTimeline(width, height int) []string {
	t := m.timeline
	titleLeft := fmt.Sprintf(" timeline %s (%d events)", t.label, len(t.events))
	titleRight := fmt.Sprintf("%s redact · %s unredact · %s close ",
		m.hk(ctxTimeline, actRedact), m.hk(ctxTimeline, actUnredact), m.hk(ctxTimeline, actClose))
	titlePad := max(1, width-segTextWidth(titleLeft)-segTextWidth(titleRight))
	out := []string{bgRow(width, colElement,
		seg{text: titleLeft, fg: colPurple, bg: colElement},
		seg{text: strings.Repeat(" ", titlePad), bg: colElement},
		seg{text: titleRight, fg: colGray, bg: colElement})}

	listH := max(1, (height-2)/2)
	if len(t.events) == 0 {
		out = append(out, bgRow(width, colPanel, seg{text: " no events recorded", fg: colTextMuted}))
	}
	end := min(len(t.events), t.offset+listH)
	for i := t.offset; i < end; i++ {
		e := t.events[i]
		bg := colPanel
		if i == t.cursor {
			bg = colElement
		}
		out = append(out, bgRow(width, bg,
			seg{text: fmt.Sprintf(" #%-3d ", e.Index), fg: colTextMuted, bg: bg},
			seg{text: e.Date + "  ", fg: colTextMuted, bg: bg},
			seg{text: expandTabs(e.Actor) + "  ", fg: colBlue, bg: bg},
			seg{text: fmt.Sprintf("%-11s ", e.Kind), fg: timelineKindColor(e.Kind), bold: true, bg: bg},
			seg{text: expandTabs(timelineSummary(e)), fg: colText, bold: i == t.cursor, bg: bg}))
	}
	for len(out) < 1+listH {
		out = append(out, blankRow(width, colPanel))
	}

	out = append(out, bgRow(width, colPanel, seg{text: strings.Repeat("─", width), fg: colBorder}))
	if e := m.timelineSelected(); e != nil {
		out = append(out, m.timelineDetail(*e, width)...)
	}
	for len(out) < height {
		out = append(out, blankRow(width, colPanel))
	}
	return out[:height]
}

// timelineDetail renders the selected event's full text, its files, and
// what reviewers have hidden from it.
func (m Model) timelineDetail(e vcs.TimelineEvent, width int) []string {
	var lines []string
	if e.RemovedBy != "" {
		lines = append(lines, bgRow(width, colPanel, seg{text: " text removed by " + expandTabs(e.RemovedBy), fg: colRed}))
	}
	if len(e.Redacted) > 0 {
		note := fmt.Sprintf(" %d redacted (%s) · %s to show the first", len(e.Redacted),
			strings.Join(e.Redacted, ", "), m.hk(ctxTimeline, actUnredact))
		lines = append(lines, bgRow(width, colPanel, seg{text: note, fg: colYellow}))
	}
	for _, f := range e.Files {
		lines = append(lines, bgRow(width, colPanel,
			seg{text: " " + statusSym(f.Status) + " ", fg: statusColors[f.Status], bold: true},
			seg{text: expandTabs(f.Path), fg: colText}))
	}
	if e.Tool != "" {
		lines = append(lines, bgRow(width, colPanel, seg{text: " " + expandTabs(e.Tool), fg: colCyan, bold: true}))
	}
	for _, line := range strings.Split(e.Text, "\n") {
		if e.Text == "" {
			break
		}
		lines = append(lines, bgRow(width, colPanel, seg{text: " " + expandTabs(line), fg: colText}))
	}
	return lines
}
