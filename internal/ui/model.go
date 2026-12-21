// Package ui implements the gojo terminal interface with Bubble Tea + Lip Gloss.
package ui

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"gojo/internal/ai"
	"gojo/internal/butter"
	"gojo/internal/config"
	"gojo/internal/jj"
	"gojo/internal/programstatus"
	"gojo/internal/vcs"
)

type viewMode int

const (
	viewLog viewMode = iota
	viewHelp
	viewFile
)

// Rebase placement options, indexed by Model.rebasePlace.
var (
	rebasePlaceFlags  = []string{"--onto", "--insert-after", "--insert-before"}
	rebasePlaceLabels = []string{"onto", "after", "before"}
)

// Model is the root Bubble Tea model.
type Model struct {
	width, height int

	cfg      config.Config
	runner   vcs.Repo
	ready    bool
	bootErr  string
	repoRoot string
	cwd      string
	home     string

	// keys is the resolved keybinding table (defaults + [keymap] overrides
	// from the config files). Set at boot; tests may replace it directly.
	keys KeyMap

	// Boot init prompt — shown when gojo starts outside a repo (boot error
	// ErrNoRepo). Stage 1 asks whether to initialize a repo in bootInitDir
	// (y: jj, or butter when jj is missing; b: butter), stage 2 asks whether
	// to --colocate a jj repo with git, stage 3 means the init is running.
	// Declining (n at stage 1) or cancelling (q/esc) falls back to the plain
	// boot-error screen. cfg isn't populated on a failed boot, so the
	// bootInit*Path fields keep the resolved binaries for the init exec;
	// bootInitErr shows the last failed init.
	bootInitStage      int
	bootInitDir        string
	bootInitErr        string
	bootInitJJPath     string
	bootInitButterPath string

	view viewMode

	// File view: browse tracked files, open one with git-blame-style
	// annotation, and inspect its history. Driven by fileViewState.
	fileView fileViewState

	entries []vcs.LogEntry
	cursor  int
	offset  int
	// logEdgeCursor is the index of the highlighted edge line within the
	// selected entry, or -1 when the cursor is on the entry itself (header +
	// body). Stepping j/k onto a "~" elided edge line sets this so enter can
	// toggle all-revisions mode; any other key resets it to -1.
	logEdgeCursor int
	statusEntries []vcs.StatusEntry
	message       string
	errMsg        string

	// showAllRev widens the log revset to "all()" instead of jj's default
	// (visible heads, minus remote-bookmark-only commits).
	showAllRev bool

	// Diff panel.
	diffOpen        bool
	diffRev         string
	diffRevPrefix   int  // shortest-unique-prefix length for diffRev (0 = none)
	diffIsRevision  bool // true: showing a revision diff (reloadable); false: a list view
	diffLoading     bool
	diffDesc        string // revision description shown above the status section
	diffStatus      []vcs.StatusEntry
	diffRows        []diffRow
	diffDigits      int    // gutter width, computed once when the diff loads
	diffRaw         string // raw list-view content (non-revision diffs)
	diffSrcRaw      string // git-format diff text behind diffRows (revision diffs)
	diffScrollY     int
	diffImageCommit string
	images          imageTerminal

	// diffCollapsed tracks which file diffs are collapsed, keyed by file path.
	// Collapsed files show only their header row (with a ▶ indicator); their
	// hunk/content rows are excluded from the layout, rendering, and chunk
	// cursor navigation.
	diffCollapsed map[string]bool

	// diffLayout is the wrapped-line layout of the diff body (the region below
	// the description/status head). Recomputed on diff load, raw-list load and
	// resize. When unset (e.g. in unit tests) the helpers below fall back to a
	// 1:1 mapping (one terminal line per row), preserving the pre-wrap
	// behaviour so scroll math stays correct without a layout.
	diffLayout diffLayout

	// Chunk cursor — navigates change chunks (contiguous add/del runs) in the
	// diff panel. diffChunks holds body-row indices per chunk; diffCurChunk /
	// diffCurLine track the focused line. Empty when the diff has no chunks or
	// is showing raw list output. diffChunksHead records the diffHeadLen() the
	// chunk indices were computed against — chunk rows embed the head length,
	// so head-length changes (status resize, AI spinner showing) invalidate
	// them.
	diffChunks     [][]int
	diffCurChunk   int
	diffCurLine    int
	diffChunksHead int

	helpScrollY int

	// Bookmark mode.
	bookmarkMode   bool
	bookmarkAction string // "" | c d f m r s t T l
	bookmarkInput  string
	acOriginal     *string
	acIdx          int

	// Tag mode.
	tagMode   bool
	tagAction string // "" | s m d l p
	tagInput  string

	// Git / remote mode.
	gitMode      bool
	remoteMode   bool
	remoteAction string // "" | a l r m s
	remoteInput  string

	// pushMode is the custom-push input (git mode, key P): the user types a
	// bookmark name (tab-completed) and optionally a remote, separated by a
	// space; enter pushes via jj git push --bookmark <bm> [--remote <r>].
	pushMode  bool
	pushInput string

	// Rebase mode. Pick up the selected commit, then move a destination
	// indicator through the log to choose where it lands.
	rebaseMode    bool
	rebaseSource  int  // index into entries of the picked-up commit
	rebaseDest    int  // index into entries of the drop target (moves with j/k)
	rebaseSubtree bool // false → -r (single), true → -s (commit + descendants)
	rebasePlace   int  // index into rebasePlaceFlags: 0 onto, 1 after, 2 before
	rebaseRevert  bool // jj revert the source at the destination instead of moving it

	// Squash mode. Pick the selected commit, then move a destination indicator
	// through the log to choose which commit to fold its changes into.
	squashMode   bool
	squashSource int // index into entries of the commit being squashed
	squashDest   int // index into entries of the target (moves with j/k)

	// Split mode. Entered from the diff panel with `x`. The user marks
	// individual files/lines to keep in the current revision; unmarked
	// changes are split into a new preceding revision via `jj split`.
	splitMode   bool
	splitMarked map[int]bool // diff row indices of marked addition/deletion lines

	// Conflict resolution view. Entered from the log/diff panel with `c` on
	// a conflicted revision: a side-by-side viewer showing side #1 vs side #2
	// of each conflicted file, resolved hunk by hunk and applied through
	// `jj resolve` with a throwaway merge tool.
	conflictOpen bool
	conflict     conflictState

	// AI describe. Generation (HTTP, read-only) runs concurrently; the jj
	// describe apply step is serialized via aiDescribeQueue so only one
	// mutating subprocess is in flight at a time — concurrent describes on
	// the same repo can corrupt the op log.
	aiLoading         map[string]bool
	aiDescribeQueue   []aiPendingDescribe
	aiDescribeRunning bool
	spinnerFrame      int
	spinnerRunning    bool

	// busy holds labels for in-flight background actions (e.g. "pushing…"),
	// shown as a prominent spinner in the status bar until each completes.
	// It's a stack so overlapping actions all keep the spinner animating.
	busy []string

	programReport  programstatus.Report
	programFailure string
	programSent    programstatus.Report
	programWriting bool

	// pendingElev is a pending elevation prompt. When an action fails with a
	// recognized "needs --flag" error, gojo asks the user whether to retry with
	// that flag appended; confirming runs pendingElev.retry.
	pendingElev *elevReq

	// Auto-refresh poll. Runs only while the terminal is focused so an idle or
	// backgrounded gojo isn't firing jj subprocesses every couple seconds.
	focused bool
	polling bool

	// scrollDragging is true while the user is click-and-dragging the
	// scrollbar thumb. Set on MouseClickMsg inside the scrollbar area and
	// cleared on MouseReleaseMsg.
	scrollDragging bool

	// Wheel coalescing. macOS trackpads emit wheel events at very high rates
	// during momentum scrolling (hundreds per second); applying each one
	// synchronously floods the message loop faster than the terminal can
	// repaint, so the app keeps visibly catching up after the fingers lift
	// (a slow CRT-like repaint crawl). Instead, the first step of a burst
	// applies immediately and further steps accumulate in wheelAccum while a
	// flush tick is pending (wheelPending); the tick applies them all in one
	// batch, bounding scroll work and repaints to the tick rate regardless of
	// event rate. wheelX/wheelY remember the pointer position of the last
	// wheel event so the hover highlight can re-anchor after the batch.
	wheelAccum   int
	wheelPending bool
	wheelX       int
	wheelY       int

	// bookmarkDrag tracks an in-progress mouse drag of a bookmark from one
	// revision to another. Set on press over a bookmark segment; cleared on
	// release (which fires jj bookmark move when the drop target differs).
	bookmarkDrag *bookmarkDragState

	// contextMenuOpen is true while the right-click context menu is displayed.
	// The menu is built per-view and rendered as a floating overlay.
	contextMenuOpen   bool
	contextMenuItems  []contextMenuItem
	contextMenuCursor int
	contextMenuOffset int
	contextMenuX      int
	contextMenuY      int
	contextMenuRef    *refInfo // bookmark/tag the menu was opened on, or nil

	// hover tracks the row/item under the mouse for visual hover highlighting.
	hover hoverState

	// Search mode — fzf-style fuzzy search across revision metadata (change
	// ID, commit ID, description, author, bookmarks, tags). Activated with /
	// from the log view; enter jumps the cursor to the selected result.
	searchMode    bool
	searchQuery   string
	searchResults []searchResult
	searchCursor  int
	searchOffset  int

	// hoverShortcut is the key hint of the shortcut button currently under
	// the mouse (in the help bar or status bar menu). Empty when none.
	hoverShortcut string

	// Rename mode — entered from the bookmark/tag context menu. The user
	// types a new name and presses enter to rename the ref.
	renameMode   bool
	renameInput  string
	renameTarget renameRef

	// Theme picker. themes is the merged list (compiled-in defaults, theme
	// files from the install/share dirs, user themes from
	// ~/.config/gojo/themes); themeName is the active theme id. themeOpen
	// shows the picker; themeReturn remembers the theme active when the
	// picker opened so esc can restore it after live previews.
	themes      []Theme
	themeName   string
	themeOpen   bool
	themeCursor int
	themeOffset int
	themeReturn string

	// timeline is the butter timeline view (key i in the log).
	timeline timelineState

	// Workspace manager. Enter switches gojo's active runner; mutations reload
	// the list. workspaceAction is "add", "rename", or "forget" while a prompt
	// captures input/confirmation.
	workspaceOpen   bool
	workspaces      []vcs.Workspace
	workspaceCursor int
	workspaceOffset int
	workspaceAction string
	workspaceInput  string
}

// NewModel builds the initial model.
func NewModel() Model {
	cwd, _ := os.Getwd()
	return Model{
		view:            viewLog,
		cwd:             cwd,
		home:            os.Getenv("HOME"),
		logEdgeCursor:   -1,
		focused:         true,
		polling:         true,
		aiLoading:       map[string]bool{},
		programReport:   programstatus.Report{State: "idle"},
		programSent:     programstatus.Report{State: "idle"},
		aiDescribeQueue: []aiPendingDescribe{},
		keys:            DefaultKeyMap(),
	}
}

// ── Messages ────────────────────────────────────────────────────────────────

type bootMsg struct {
	cfg    config.Config
	err    error
	themes []Theme
}

// initDoneMsg reports the outcome of jj git init from the boot prompt. On
// success boot is re-run so the new repo is detected like a normal startup.
type initDoneMsg struct{ err error }

type refreshMsg struct {
	entries []vcs.LogEntry
	logErr  error
	status  []vcs.StatusEntry
	statErr error
}

type diffLoadedMsg struct {
	commit string
	rev    string
	desc   string
	status []vcs.StatusEntry
	rows   []diffRow
	err    error
	// raw is the git-format diff text the rows were built from; kept on the
	// model so refresh reloads can be cheaply detected as unchanged.
	raw string
	// unchanged means the reload produced identical content to what is
	// already displayed; rows/raw/desc are unset and must be preserved.
	unchanged bool
}

// diffHighlightedMsg replaces fast plain diff rows with syntax-highlighted
// rows after the panel is already usable. raw and style reject stale work.
type diffHighlightedMsg struct {
	rev   string
	raw   string
	style string
	dark  bool
	rows  []diffRow
}

type actionDoneMsg struct {
	message string
	err     error
	refresh bool
	// elev, when non-nil, means the action failed with an error that an
	// elevation flag could fix; Update stashes it as pendingElev so the user
	// can confirm a retry instead of seeing a bare error.
	elev *elevReq
}

// elevReq describes a pending elevation prompt: re-run a failed operation
// with an extra trailing flag (e.g. --ignore-immutable, --allow-backwards).
// retry produces the tea.Cmd that re-runs the operation with the flag added;
// it may be a captured subprocess (actionDoneMsg result) or an ExecProcess
// (editor flows like describe), which is why it returns a Cmd rather than an
// error.
type elevReq struct {
	flag   string         // the flag a retry appends (e.g. "--ignore-immutable")
	reason string         // short description of why elevation is needed
	retry  func() tea.Cmd // re-run the operation with the flag added
}

// aiPendingDescribe holds a generated AI message waiting to be applied via
// jj describe. Items are queued so describes run one at a time.
type aiPendingDescribe struct {
	changeID string
	message  string
}

// aiGeneratedMsg is returned when the AI has generated a commit message but
// before it has been applied to the repo. The apply step is serialized via
// aiDescribeQueue to prevent concurrent jj describe operations.
type aiGeneratedMsg struct {
	changeID string
	message  string
	err      error
}

// aiAppliedMsg is returned after jj describe has been applied (or failed).
type aiAppliedMsg struct {
	changeID string
	message  string
	err      error
	// elev, when non-nil, means the AI message was generated but applying it
	// failed with an elevatable error; Update stashes it as pendingElev so the
	// user can confirm reapplying the message with the flag appended.
	elev *elevReq
}

type describeFinishedMsg struct {
	changeID string
	err      error
}

type squashFinishedMsg struct {
	from string
	into string
	err  error
}

// newCreatedMsg is returned after `jj new` creates a revision on top of
// another, carrying the new working-copy entry so the diff can track it.
type newCreatedMsg struct {
	entry *vcs.LogEntry
	err   error
	elev  *elevReq
}

type listLoadedMsg struct {
	title   string
	content string
	err     error
}

type spinnerTickMsg struct{}

type pollMsg struct{}

// wheelTickMsg fires the coalesced wheel flush; see the wheelAccum fields.
type wheelTickMsg struct{}

// File-view messages.
type fileListMsg struct {
	files []string
	err   error
}

type fileAnnotateMsg struct {
	path  string
	lines []vcs.AnnotateLine
	err   error
}

type fileHistoryMsg struct {
	entries []vcs.LogEntry
	err     error
}

type workspaceListMsg struct {
	workspaces []vcs.Workspace
	err        error
}

type workspaceDoneMsg struct {
	message string
	err     error
}

// ── Init ────────────────────────────────────────────────────────────────────

// Init kicks off configuration loading, the auto-refresh poll loop, and the
// top-bar animation tick.
func (m Model) Init() tea.Cmd {
	return tea.Sequence(
		tea.Raw(programstatus.Report{State: "idle"}.Sequence()+kittyQuery),
		tea.Batch(boot, pollTick(), tea.RequestBackgroundColor),
	)
}

func boot() tea.Msg {
	cfg, err := config.LoadConfig()
	return bootMsg{cfg: cfg, err: err, themes: LoadThemes()}
}

// newRepo opens the discovered repository with its backend.
func newRepo(cfg config.Config) vcs.Repo {
	if cfg.Backend == vcs.Butter {
		return butter.New(cfg.ButterPath, cfg.RepoRoot)
	}
	return jj.NewRunner(cfg.JJPath, cfg.RepoRoot)
}

// initRepoCmd runs jj git init (--colocate optional) in the directory gojo
// was started in, answering the boot init prompt. Reports via initDoneMsg.
func (m Model) initRepoCmd(colocate bool) tea.Cmd {
	jjPath, dir := m.bootInitJJPath, m.bootInitDir
	return func() tea.Msg {
		return initDoneMsg{err: jj.GitInitDir(jjPath, dir, colocate)}
	}
}

// initButterCmd runs butter init in the directory gojo was started in.
func (m Model) initButterCmd() tea.Cmd {
	butterPath, dir := m.bootInitButterPath, m.bootInitDir
	return func() tea.Msg {
		return initDoneMsg{err: butter.Init(butterPath, dir)}
	}
}

// ── Commands ────────────────────────────────────────────────────────────────

func (m Model) refreshCmd() tea.Cmd {
	r := m.runner
	return func() tea.Msg {
		// jj log and jj status are independent subprocesses; run them
		// concurrently to halve the latency of each refresh.
		var (
			entries []vcs.LogEntry
			logErr  error
			status  []vcs.StatusEntry
			statErr error
		)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			if m.showAllRev {
				// No -n cap: stream every revision down to the root. Rendering is
				// windowed (logview.go), so only visible rows are styled.
				entries, logErr = r.LogRevset("all()", 0)
			} else {
				entries, logErr = r.Log(50)
			}
		}()
		go func() { defer wg.Done(); status, statErr = r.Status() }()
		wg.Wait()
		return refreshMsg{entries: entries, logErr: logErr, status: status, statErr: statErr}
	}
}

func (m Model) openDiffCmd(commitID, changeID string) tea.Cmd {
	r := m.runner
	return func() tea.Msg {
		pinned, err := r.CommitID(commitID)
		if err != nil {
			return diffLoadedMsg{rev: changeID, err: err}
		}
		// The three queries are independent subprocesses; run them
		// concurrently to cut the diff-open latency.
		var (
			status []vcs.StatusEntry
			desc   string
		)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); status, _ = r.DiffSummary(pinned) }()
		go func() { defer wg.Done(); desc, _ = r.Description(pinned) }()
		diff, err := r.Diff(pinned)
		wg.Wait()
		if err != nil {
			return diffLoadedMsg{rev: changeID, err: err}
		}

		// Detect no-change reloads: the auto-refresh poll reloads the open
		// diff every couple of seconds and almost always finds it identical.
		// Skipping re-parsing, chroma re-highlighting, and the layout/chunk
		// recompute saves substantial background CPU. Only safe for a refresh
		// of the currently open, fully loaded revision — a fresh open
		// (diffLoading) must always render, even when the text matches.
		if !m.diffLoading && m.diffIsRevision && changeID == m.diffRev &&
			diff == m.diffSrcRaw && (desc == "" || desc == m.diffDesc) {
			return diffLoadedMsg{rev: changeID, status: status, unchanged: true}
		}
		return diffLoadedMsg{rev: changeID, commit: pinned, desc: desc, status: status, rows: renderDiffPlain(diff), raw: diff}
	}
}

func (m Model) highlightDiffCmd(rev, raw string) tea.Cmd {
	return func() tea.Msg {
		_, style := chromaStyle()
		dark := hasDarkBackground
		return diffHighlightedMsg{rev: rev, raw: raw, style: style, dark: dark, rows: renderDiff(raw)}
	}
}

// openEntryDiff pins divergent previews to the selected version, including
// background refreshes; a shared change ID cannot identify that version.
func (m Model) openEntryDiff(e vcs.LogEntry) (tea.Model, tea.Cmd) {
	rev, prefix := e.ChangeID, e.ChangeIDPrefixLen
	if e.IsDivergent {
		rev, prefix = e.CommitID, e.CommitIDPrefixLen
	}
	return m.openRevisionDiff(rev, e.CommitID, prefix, e.Subject)
}

// openRevisionDiff switches the model to the diff panel for a revision and
// returns the command to load it. changeID is the panel's revset (a stable
// change ID or a pinned divergent commit ID); commitID is what jj diff resolves.
func (m Model) openRevisionDiff(changeID, commitID string, prefixLen int, subject string) (tea.Model, tea.Cmd) {
	m.diffOpen = true
	m.diffRev = changeID
	m.diffRevPrefix = prefixLen
	m.diffIsRevision = true
	m.diffLoading = true
	m.diffScrollY = 0
	m.diffDesc = subject
	m.diffRaw = ""
	m.diffSrcRaw = ""
	m.diffRows = nil
	m.diffStatus = nil
	m.diffChunks = nil
	m.diffLayout = diffLayout{} // stale layout from the previous view must not survive into the loading frame
	return m, m.openDiffCmd(commitID, changeID)
}

func (m Model) simpleCmd(fn func() error, okMsg string) tea.Cmd {
	return func() tea.Msg {
		if err := fn(); err != nil {
			return actionDoneMsg{err: err}
		}
		return actionDoneMsg{message: okMsg, refresh: true}
	}
}

// actionSpec describes a runnable jj operation that may be retried with an
// elevation flag. elevate, when non-nil, rebuilds the operation with an extra
// trailing flag appended — used when the first attempt fails with a
// recognized "needs --flag" error (see jj.DetectElevation).
type actionSpec struct {
	run     func() error
	okMsg   string
	elevate func(flag string) func() error
}

// actionCmd runs spec.run. On an elevatable failure it attaches an elevReq to
// the resulting actionDoneMsg so Update can prompt the user; otherwise it
// behaves like simpleCmd. A nil elevate means the operation is never
// elevatable (e.g. undo/redo).
func (m Model) actionCmd(spec actionSpec) tea.Cmd {
	return func() tea.Msg {
		if err := spec.run(); err != nil {
			if spec.elevate != nil {
				if flag, reason := m.runner.DetectElevation(err.Error()); flag != "" {
					retryFn := spec.elevate(flag)
					return actionDoneMsg{
						err: err,
						elev: &elevReq{
							flag:   flag,
							reason: reason,
							retry:  func() tea.Cmd { return m.syncFnCmd(retryFn, spec.okMsg) },
						},
					}
				}
			}
			return actionDoneMsg{err: err}
		}
		return actionDoneMsg{message: spec.okMsg, refresh: true}
	}
}

// syncFnCmd runs a captured-subprocess operation (fn) and wraps its result in
// an actionDoneMsg. Used for elevation retries: the returned msg has no elev
// attached, so a second failure does not re-prompt (avoids loops).
func (m Model) syncFnCmd(fn func() error, okMsg string) tea.Cmd {
	return func() tea.Msg {
		if err := fn(); err != nil {
			return actionDoneMsg{err: err}
		}
		return actionDoneMsg{message: okMsg, refresh: true}
	}
}

// busyActionCmd runs an actionSpec while showing a prominent spinner labelled
// `label` in the status bar. It pushes the label onto the busy stack, starts
// the spinner tick, and runs the underlying actionCmd.
func (m Model) busyActionCmd(label string, spec actionSpec) (tea.Model, tea.Cmd) {
	m, tick := m.startBusy(label)
	return m, tea.Batch(tick, m.actionCmd(spec))
}

// busySimpleCmd is the simpleCmd variant of busyActionCmd for non-elevatable
// operations (e.g. undo/redo).
func (m Model) busySimpleCmd(label string, fn func() error, okMsg string) (tea.Model, tea.Cmd) {
	m, tick := m.startBusy(label)
	return m, tea.Batch(tick, m.simpleCmd(fn, okMsg))
}

// aiGenerateCmd calls the AI provider to generate a commit message for changeID.
// This is safe to run concurrently with other generations (read-only: it
// fetches the diff and generates a message but does not mutate the repo).
func (m Model) aiGenerateCmd(changeID string) tea.Cmd {
	r, settings := m.runner, m.cfg.AI()
	return func() tea.Msg {
		msg, err := ai.Describe(settings, func() (string, error) { return r.Diff(changeID) })
		return aiGeneratedMsg{changeID: changeID, message: msg, err: err}
	}
}

// aiApplyCmd runs jj describe with the AI-generated message. This must be
// serialized — only one describe should be in flight at a time to avoid
// concurrent mutating operations on the same repo.
func (m Model) aiApplyCmd(changeID, message string) tea.Cmd {
	r := m.runner
	return func() tea.Msg {
		if err := r.Describe(changeID, message); err != nil {
			if flag, reason := m.runner.DetectElevation(err.Error()); flag != "" {
				return aiAppliedMsg{
					changeID: changeID,
					err:      err,
					elev: &elevReq{
						flag:   flag,
						reason: reason,
						retry: func() tea.Cmd {
							return m.syncFnCmd(func() error { return r.Describe(changeID, message, flag) }, "AI described "+changeID)
						},
					},
				}
			}
			return aiAppliedMsg{changeID: changeID, err: err}
		}
		return aiAppliedMsg{changeID: changeID, message: message}
	}
}

// startNextAIDescribe pops the next pending AI describe from the queue and
// fires aiApplyCmd for it. Returns nil cmd if the queue is empty.
func (m Model) startNextAIDescribe() (Model, tea.Cmd) {
	if len(m.aiDescribeQueue) == 0 {
		m.aiDescribeRunning = false
		return m, nil
	}
	next := m.aiDescribeQueue[0]
	m.aiDescribeQueue = m.aiDescribeQueue[1:]
	m.aiDescribeRunning = true
	return m, m.aiApplyCmd(next.changeID, next.message)
}

// describeCmd edits changeID's description in $EDITOR, suspending the TUI,
// with optional extra trailing flags, used for elevation retries on
// immutable commits.
func (m Model) describeCmd(changeID string, extra ...string) tea.Cmd {
	done := func(err error) tea.Msg {
		return describeFinishedMsg{changeID: changeID, err: err}
	}
	c, err := m.runner.DescribeCommand(changeID, extra...)
	if err != nil {
		return func() tea.Msg { return done(err) }
	}
	return tea.ExecProcess(c, done)
}

// squashCmd folds the changes of `from` into `into`. Run via ExecProcess (not a
// captured subprocess) because jj opens $EDITOR to combine descriptions when
// both revisions have one — a captured run with no TTY would fail that case.
func (m Model) squashCmd(from, into string) tea.Cmd {
	done := func(err error) tea.Msg {
		return squashFinishedMsg{from: from, into: into, err: err}
	}
	c, err := m.runner.SquashCommand(from, into)
	if err != nil {
		return func() tea.Msg { return done(err) }
	}
	return tea.ExecProcess(c, done)
}

// newOnRevCmd runs `jj new -r <rev>` and, on success, fetches the new working
// copy's log entry so the caller can open a diff on it. Extra flags are
// appended for elevation retries.
func (m Model) newOnRevCmd(rev string, extra ...string) tea.Cmd {
	r := m.runner
	return func() tea.Msg {
		if err := r.New(rev, extra...); err != nil {
			if len(extra) == 0 {
				if flag, reason := m.runner.DetectElevation(err.Error()); flag != "" {
					return newCreatedMsg{
						err: err,
						elev: &elevReq{
							flag:   flag,
							reason: reason,
							retry:  func() tea.Cmd { return m.newOnRevCmd(rev, flag) },
						},
					}
				}
			}
			return newCreatedMsg{err: err}
		}
		entry, err := r.WorkingCopyEntry()
		if err != nil {
			return newCreatedMsg{err: err}
		}
		return newCreatedMsg{entry: entry}
	}
}

func listCmd(fn func() (string, error), title string) tea.Cmd {
	return func() tea.Msg {
		out, err := fn()
		return listLoadedMsg{title: title, content: out, err: err}
	}
}

func spinnerTick() tea.Cmd {
	return tea.Tick(100*time.Millisecond, func(time.Time) tea.Msg {
		return spinnerTickMsg{}
	})
}

// spinnerActive reports whether any animated spinner is needed right now:
// an AI describe in flight, or any background action on the busy stack.
func (m Model) spinnerActive() bool {
	return len(m.aiLoading) > 0 || len(m.busy) > 0
}

// startBusy pushes a background-action label onto the busy stack and ensures
// the spinner tick loop is running, returning the updated model and a tick
// command (nil if the loop is already going).
func (m Model) startBusy(label string) (Model, tea.Cmd) {
	m.busy = append(m.busy, label)
	if !m.spinnerRunning {
		m.spinnerRunning = true
		return m, spinnerTick()
	}
	return m, nil
}

// popBusy removes the most recent background-action label (LIFO) once its
// action completes. The spinner loop self-stops on its next tick when nothing
// remains active.
func (m *Model) popBusy() {
	if len(m.busy) > 0 {
		m.busy = m.busy[:len(m.busy)-1]
	}
}

func pollTick() tea.Cmd {
	return tea.Tick(2*time.Second, func(time.Time) tea.Msg {
		return pollMsg{}
	})
}

// wheelFlushInterval is the cadence at which coalesced wheel steps are
// applied. Matches the renderer's 60 FPS repaint cap: during a scroll burst
// at most one scroll state is computed per frame no matter how many wheel
// events arrived in between.
const wheelFlushInterval = 16 * time.Millisecond

func wheelTick() tea.Cmd {
	return tea.Tick(wheelFlushInterval, func(time.Time) tea.Msg {
		return wheelTickMsg{}
	})
}

// refreshFocusedCmds builds the refresh work shared by focus and poll: reload
// the log + status, plus the open diff when it's a revision view.
func (m Model) refreshFocusedCmds() []tea.Cmd {
	cmds := []tea.Cmd{m.refreshCmd()}
	if m.diffOpen && m.diffIsRevision && !m.splitMode {
		// diffRev follows a change ID, or pins a divergent version by commit ID.
		cmds = append(cmds, m.openDiffCmd(m.diffRev, m.diffRev))
	}
	return cmds
}

// ── Update ──────────────────────────────────────────────────────────────────

// Update handles messages and synchronizes terminal graphics and program status.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	wasBusy, previousError := m.spinnerActive() || m.bootInitStage == 3, m.programError()
	m.applyImageMessage(msg)
	updated, cmd := m.update(msg)
	m = updated.(Model)
	graphics := m.syncImages()
	status := m.syncProgramStatus(msg, wasBusy, previousError)
	if graphics == nil && status == nil {
		return m, cmd
	}
	return m, tea.Batch(cmd, graphics, status)
}

func (m Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	// Terminal-reported OS dark/light scheme change (mode 2031 DSR, parsed by
	// Ultraviolet; see darkmode.go). Applies in every view.
	if dark, ok := decodeColorScheme(msg); ok {
		m.applyColorScheme(dark)
		return m, nil
	}

	switch msg := msg.(type) {
	case tea.BackgroundColorMsg:
		m.applyColorScheme(msg.IsDark())
		return m, nil

	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.recomputeOffset()
		if m.diffOpen {
			// Wrapping depends on width, so rebuild the layout before clamping.
			m.computeDiffLayout()
			// Preserve the user's scroll position (which may be free-scrolled to
			// show the status section); just clamp into the valid range for the
			// new height.
			m.diffClampMax()
			if r := m.diffCursorBodyRow(); r >= 0 && !m.diffBodyRowVisible(r) {
				// Only re-anchor if the cursor itself fell out of view.
				m.diffFollowCursor()
			}
		}
		if m.view == viewFile && m.fileView.phase == fileBlame {
			m.fileView.buildBlameCache(m.width, fileViewContentH(m))
		}
		if m.conflictOpen {
			m.conflictClampScroll()
			m.conflictFollowCursor()
		}
		return m, nil

	case bootMsg:
		m.keys = newKeyMap(msg.cfg.Keymap)
		// Apply the configured theme before any UI draws — the boot init and
		// error screens use the palette too.
		m.themes = msg.themes
		if len(m.themes) == 0 {
			m.themes = compiledThemes()
		}
		m.applyThemeByName(msg.cfg.Theme)
		if msg.err != nil {
			// Outside any jj repo: offer to initialize one (and optionally
			// colocate with git) instead of showing a bare error.
			if errors.Is(msg.err, vcs.ErrNoRepo) {
				m.bootInitStage = 1
				m.bootInitDir = m.cwd
				m.bootInitErr = ""
				m.bootInitJJPath = msg.cfg.JJPath
				m.bootInitButterPath = msg.cfg.ButterPath
				return m, nil
			}
			m.bootErr = msg.err.Error()
			return m, nil
		}
		m.cfg = msg.cfg
		m.runner = newRepo(msg.cfg)
		m.repoRoot = msg.cfg.RepoRoot
		m.ready = true
		m.message = "refreshing…"
		return m, m.refreshCmd()

	case initDoneMsg:
		if msg.err != nil {
			// Back to the init question so the user sees what failed.
			m.bootInitStage = 1
			m.bootInitErr = msg.err.Error()
			return m, nil
		}
		m.bootInitStage = 0
		m.bootInitErr = ""
		// The repo now exists; re-run the full boot against it.
		return m, boot

	case refreshMsg:
		if msg.logErr != nil {
			m.errMsg = msg.logErr.Error()
		} else {
			selected := m.selectedEntry()
			var searchSelected *vcs.LogEntry
			if m.searchMode && m.searchCursor < len(m.searchResults) {
				searchSelected = &m.entries[m.searchResults[m.searchCursor].entryIdx]
			}
			m.entries = msg.entries
			if i := refreshedEntryIndex(m.entries, selected); i >= 0 {
				m.cursor = i
			}
			if m.searchMode {
				m.searchFilter()
				if idx := refreshedEntryIndex(m.entries, searchSelected); idx >= 0 {
					for i, result := range m.searchResults {
						if result.entryIdx == idx {
							m.searchCursor = i
							break
						}
					}
				}
			}
			m.errMsg = ""
			m.message = ""
		}
		if msg.statErr != nil {
			m.errMsg = msg.statErr.Error()
		} else {
			m.statusEntries = msg.status
		}
		if m.cursor >= len(m.entries) {
			m.cursor = len(m.entries) - 1
		}
		if m.cursor < 0 {
			m.cursor = 0
		}
		m.recomputeOffset()
		return m, nil

	case diffLoadedMsg:
		if msg.rev != m.diffRev {
			return m, nil
		}
		m.diffLoading = false
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			return m, nil
		}
		// A revision diff is reloaded on every focus/poll refresh. Treat that as
		// a refresh (not a fresh open) so the user's cursor position survives —
		// otherwise the 2s poll yanks navigation back to the first chunk.
		isRefresh := m.diffIsRevision && msg.rev == m.diffRev && len(m.diffRows) > 0

		// Content identical to what's displayed: keep rows, layout, collapsed
		// state, cursor, and scroll. Only the status summary may differ.
		if msg.unchanged {
			if !isRefresh {
				// The command was created against a previously open revision;
				// the current view's own load is in flight. Drop it.
				return m, nil
			}
			m.diffStatus = msg.status
			// Chunk indices embed the head length; recompute if the head
			// shifted (status row count change, AI spinner shown/hidden).
			if head := m.diffHeadLen(); head != m.diffChunksHead {
				m.diffChunks = computeDiffChunks(m.diffRows, head, m.diffCollapsed)
				m.diffChunksHead = head
				if len(m.diffChunks) > 0 {
					if m.diffCurChunk >= len(m.diffChunks) {
						m.diffCurChunk = len(m.diffChunks) - 1
					}
					if m.diffCurLine >= len(m.diffChunks[m.diffCurChunk]) {
						m.diffCurLine = len(m.diffChunks[m.diffCurChunk]) - 1
					}
				}
				m.diffClampMax()
				if r := m.diffCursorBodyRow(); r >= 0 && !m.diffBodyRowVisible(r) {
					m.diffFollowCursor()
				}
			}
			return m, nil
		}

		if !isRefresh {
			m.diffCollapsed = nil
		}
		// Update the description; keep the instant subject shown during loading
		// when the fetch returned nothing (e.g. a transient jj failure).
		if msg.desc != "" {
			m.diffDesc = msg.desc
		}
		m.diffStatus = msg.status
		m.diffRows = msg.rows
		m.diffImageCommit = ""
		if hasImageRows(msg.rows) {
			m.diffImageCommit = msg.commit
		}
		m.diffSrcRaw = msg.raw
		m.diffDigits = maxLineDigits(msg.rows)
		m.computeDiffLayout()
		m.diffChunks = computeDiffChunks(msg.rows, m.diffHeadLen(), m.diffCollapsed)
		m.diffChunksHead = m.diffHeadLen()
		if !isRefresh {
			m.diffCurChunk = 0
			m.diffCurLine = 0
		} else if len(m.diffChunks) > 0 {
			// The diff may have changed shape; clamp the cursor back into range.
			if m.diffCurChunk >= len(m.diffChunks) {
				m.diffCurChunk = len(m.diffChunks) - 1
			}
			if m.diffCurLine >= len(m.diffChunks[m.diffCurChunk]) {
				m.diffCurLine = len(m.diffChunks[m.diffCurChunk]) - 1
			}
		}
		// Preserve the viewport across a refresh (the user may have free-scrolled
		// to the status section); only re-anchor if the cursor fell out of view.
		m.diffClampMax()
		if r := m.diffCursorBodyRow(); r >= 0 && !m.diffBodyRowVisible(r) {
			m.diffFollowCursor()
		}
		if msg.raw != "" {
			if hasImageRows(msg.rows) && msg.commit != "" {
				return m, tea.Batch(m.highlightDiffCmd(msg.rev, msg.raw), m.loadImagesCmd())
			}
			return m, m.highlightDiffCmd(msg.rev, msg.raw)
		}
		return m, nil

	case diffHighlightedMsg:
		_, style := chromaStyle()
		if !m.diffOpen || !m.diffIsRevision || msg.rev != m.diffRev ||
			msg.raw != m.diffSrcRaw || msg.style != style || msg.dark != hasDarkBackground ||
			len(msg.rows) != len(m.diffRows) {
			return m, nil
		}
		preserveImages(msg.rows, m.diffRows)
		m.diffRows = msg.rows
		return m, nil

	case actionDoneMsg:
		// Whatever the outcome, the action is no longer in flight.
		m.popBusy()
		if msg.err != nil {
			if msg.elev != nil {
				// Surface the elevation prompt instead of the bare error.
				m.pendingElev = msg.elev
				m.errMsg = ""
				return m, nil
			}
			m.errMsg = msg.err.Error()
			return m, nil
		}
		m.message = msg.message
		if msg.refresh {
			return m, m.refreshCmd()
		}
		return m, nil

	case listLoadedMsg:
		m.popBusy()
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			return m, nil
		}
		m.diffOpen = true
		m.diffRev = msg.title
		m.diffRevPrefix = 0
		m.diffIsRevision = false
		m.diffRaw = msg.content
		m.diffSrcRaw = ""
		m.diffRows = nil
		m.diffStatus = nil
		m.diffChunks = nil
		m.diffDesc = ""
		m.diffLoading = false
		m.diffScrollY = 0
		m.computeDiffLayout()
		return m, nil

	case aiGeneratedMsg:
		if msg.err != nil {
			delete(m.aiLoading, msg.changeID)
			m.errMsg = msg.err.Error()
			return m, nil
		}
		// Queue the describe; run immediately if nothing is in flight.
		if m.aiDescribeRunning {
			m.aiDescribeQueue = append(m.aiDescribeQueue, aiPendingDescribe{
				changeID: msg.changeID,
				message:  msg.message,
			})
			return m, nil
		}
		m.aiDescribeRunning = true
		return m, m.aiApplyCmd(msg.changeID, msg.message)

	case aiAppliedMsg:
		delete(m.aiLoading, msg.changeID)
		if msg.err != nil {
			if msg.elev != nil {
				m.pendingElev = msg.elev
				m.errMsg = ""
				m, next := m.startNextAIDescribe()
				return m, next
			}
			m.errMsg = msg.err.Error()
			m, next := m.startNextAIDescribe()
			if next != nil {
				return m, tea.Batch(append([]tea.Cmd{next}, m.refreshFocusedCmds()...)...)
			}
			return m, tea.Batch(m.refreshFocusedCmds()...)
		}
		m.message = "AI described " + msg.changeID + ": " + msg.message
		cmds := m.refreshFocusedCmds()
		m, next := m.startNextAIDescribe()
		if next != nil {
			cmds = append(cmds, next)
		}
		return m, tea.Batch(cmds...)

	case describeFinishedMsg:
		if msg.err != nil {
			m.errMsg = msg.err.Error()
		} else {
			m.message = "described " + msg.changeID
		}
		return m, tea.Batch(m.refreshFocusedCmds()...)

	case squashFinishedMsg:
		if msg.err != nil {
			m.errMsg = msg.err.Error()
		} else {
			m.message = "squashed " + msg.from + " into " + msg.into
		}
		return m, m.refreshCmd()

	case splitFinishedMsg:
		m.popBusy()
		if msg.err != nil {
			if msg.elev != nil {
				m.pendingElev = msg.elev
				m.errMsg = ""
				return m, nil
			}
			m.errMsg = msg.err.Error()
			return m, m.refreshCmd()
		}
		m.message = "split " + msg.rev
		// Auto-route: open the diff of the newly created (selected) revision
		// so the user can immediately inspect what was split off.
		if msg.selectedRev != "" {
			m.diffRev = msg.selectedRev
			m.diffRevPrefix = 0
			m.diffIsRevision = true
			m.diffLoading = true
			m.diffScrollY = 0
			m.diffDesc = ""
			m.diffRaw = ""
			m.diffSrcRaw = ""
			m.diffRows = nil
			m.diffStatus = nil
			m.diffChunks = nil
			m.diffLayout = diffLayout{}
			return m, tea.Batch(m.refreshCmd(), m.openDiffCmd(msg.selectedRev, msg.selectedRev))
		}
		return m, m.refreshCmd()

	case conflictLoadedMsg:
		m.popBusy()
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			return m, nil
		}
		if len(msg.files) == 0 {
			m.message = "no conflicts at " + msg.rev
			return m, nil
		}
		m.conflict = conflictState{rev: msg.rev, revPrefix: msg.revPrefix, files: msg.files}
		m.conflictOpen = true
		m.errMsg = ""
		m.message = ""
		// Land on the first resolvable file and its first conflict.
		for i := range m.conflict.files {
			if m.conflict.files[i].resolvable() {
				m.conflict.cur = i
				break
			}
		}
		if f := m.curConflictFile(); f != nil && len(f.conflicts) > 0 {
			m.conflict.cursor = 0
			m.conflictFollowCursor()
		}
		return m, nil

	case resolveFinishedMsg:
		m.popBusy()
		if msg.err != nil {
			if msg.elev != nil {
				// Surface the elevation prompt instead of the bare error.
				m.pendingElev = msg.elev
				m.errMsg = ""
				return m, nil
			}
			m.errMsg = msg.err.Error()
			return m, m.refreshCmd()
		}
		for i := range m.conflict.files {
			if m.conflict.files[i].path == msg.path {
				m.conflict.files[i].done = true
			}
		}
		m.message = "resolved " + msg.path
		// Advance to the next resolvable-but-unapplied file, or close the
		// view when every conflicted file is done.
		next, hasPending := -1, false
		for i := range m.conflict.files {
			if m.conflict.files[i].resolvable() && !m.conflict.files[i].done {
				hasPending = true
				if next < 0 {
					next = i
				}
			}
		}
		if !hasPending {
			m.conflictOpen = false
			m.message = "resolved " + msg.path + " — all conflicts done"
			return m, m.refreshCmd()
		}
		if next >= 0 && next != m.conflict.cur {
			m.conflict.cur = next
			m.conflict.scrollY = 0
			m.conflict.cursor = 0
			m.conflictFollowCursor()
		}
		return m, m.refreshCmd()

	case newCreatedMsg:
		m.popBusy()
		if msg.err != nil {
			if msg.elev != nil {
				m.pendingElev = msg.elev
				m.errMsg = ""
				return m, nil
			}
			m.errMsg = msg.err.Error()
			return m, m.refreshCmd()
		}
		m.message = "created new change"
		if msg.entry != nil {
			m.diffOpen = true
			m.diffRev = msg.entry.ChangeID
			m.diffRevPrefix = msg.entry.ChangeIDPrefixLen
			m.diffIsRevision = true
			m.diffLoading = true
			m.diffScrollY = 0
			m.diffDesc = msg.entry.Subject
			m.diffRaw = ""
			m.diffSrcRaw = ""
			m.diffRows = nil
			m.diffStatus = nil
			m.diffChunks = nil
			m.diffLayout = diffLayout{}
			m.cursor = 0
			m.recomputeOffset()
			return m, tea.Batch(m.refreshCmd(), m.openDiffCmd(msg.entry.CommitID, msg.entry.ChangeID))
		}
		return m, m.refreshCmd()

	case spinnerTickMsg:
		m.spinnerFrame++
		if m.spinnerActive() {
			return m, spinnerTick()
		}
		m.spinnerRunning = false
		return m, nil

	case wheelTickMsg:
		return m.flushWheel()

	case tea.FocusMsg:
		// Terminal regained focus: the working copy may have changed underneath
		// us (edits in another window, builds, etc.). Refresh immediately and
		// (re)start the poll loop if it isn't already running.
		if !m.ready {
			return m, nil
		}
		m.focused = true
		cmds := m.refreshFocusedCmds()
		if !m.polling {
			m.polling = true
			cmds = append(cmds, pollTick())
		}
		return m, tea.Batch(cmds...)

	case tea.BlurMsg:
		// Terminal lost focus: stop refreshing. The poll loop self-terminates on
		// its next tick when it sees !focused.
		m.focused = false
		m.hover.valid = false
		m.hoverShortcut = ""
		return m, nil

	case pollMsg:
		// Drop the loop when unfocused or not ready; FocusMsg restarts it.
		if !m.ready || !m.focused {
			m.polling = false
			return m, nil
		}
		return m, tea.Batch(append(m.refreshFocusedCmds(), pollTick())...)

	case fileListMsg:
		m.popBusy()
		if msg.err != nil {
			m.fileView.err = msg.err.Error()
			return m, nil
		}
		m.fileView.err = ""
		m.fileView = newFileViewState(msg.files)
		return m, nil

	case fileAnnotateMsg:
		m.popBusy()
		if msg.err != nil {
			m.fileView.err = msg.err.Error()
			return m, nil
		}
		m.fileView.err = ""
		m.fileView.path = msg.path
		m.fileView.lines = msg.lines
		m.fileView.highlights = nil // recompute lazily for the new file
		m.fileView.cursorY = 0
		m.fileView.phase = fileBlame
		m.fileView.buildBlameCache(m.width, fileViewContentH(m))
		return m, nil

	case fileHistoryMsg:
		m.popBusy()
		if msg.err != nil {
			m.fileView.err = msg.err.Error()
			return m, nil
		}
		m.fileView.err = ""
		m.fileView.hist = msg.entries
		m.fileView.histCur = 0
		m.fileView.histOff = 0
		m.fileView.phase = fileHistory
		return m, nil

	case timelineLoadedMsg:
		return m.handleTimelineLoaded(msg)

	case timelineSignedMsg:
		return m.handleTimelineSigned(msg)

	case reviewFinishedMsg:
		if msg.err != nil {
			m.errMsg = msg.err.Error()
		} else {
			m.message = "reviewed " + msg.changeID
		}
		return m, m.refreshCmd()

	case workspaceListMsg:
		m.popBusy()
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			return m, nil
		}
		m.workspaces = msg.workspaces
		m.workspaceClamp()
		m.errMsg = ""
		return m, nil

	case workspaceDoneMsg:
		m.popBusy()
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			return m, nil
		}
		m.message = msg.message
		m.workspaceAction = ""
		m.workspaceInput = ""
		m, tick := m.startBusy("loading workspaces…")
		return m, tea.Batch(tick, m.loadWorkspacesCmd(), m.refreshCmd())

	case tea.MouseMsg:
		if m.contextMenuOpen {
			return m.handleContextMenuMouse(msg)
		}
		return m.handleMouse(msg)

	case tea.PasteMsg:
		return m.handlePaste(msg.Content), nil

	case tea.KeyPressMsg:
		return m.handleKey(msg)
	}

	return m, nil
}

// handlePaste inserts bracketed-paste content only into active text inputs.
// Paste data must bypass keybindings: pasting "q" into a query is text, not
// the cancel action associated with a q key press.
func (m Model) handlePaste(content string) Model {
	content = singleLinePaste(content)
	if content == "" || !m.ready {
		return m
	}
	if m.searchMode {
		m.searchQuery += content
		m.searchFilter()
		return m
	}
	if m.workspaceOpen && m.workspaceAction != "" && m.workspaceAction != actForget {
		m.workspaceInput += content
		return m
	}
	if m.view == viewFile && m.fileView.phase == filePicker {
		fv := &m.fileView
		if len(fv.files) == 0 {
			return m
		}
		fv.fzfActive = true
		fv.fzfQuery += content
		fv.fzfCursor = 0
		fv.fzfOffset = 0
		fv.fzfFilter()
		return m
	}
	if m.bookmarkMode && m.bookmarkAction != "" {
		m.bookmarkInput += content
		m.acOriginal = nil
		m.acIdx = 0
		return m
	}
	if m.tagMode && m.tagAction != "" {
		m.tagInput += content
		m.acOriginal = nil
		m.acIdx = 0
		return m
	}
	if m.renameMode {
		m.renameInput += content
		return m
	}
	if m.gitMode {
		switch {
		case m.pushMode:
			m.pushInput += content
			m.acOriginal = nil
			m.acIdx = 0
		case m.remoteMode && m.remoteAction != "":
			m.remoteInput += content
		}
	}
	return m
}

func singleLinePaste(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case '\r', '\n', '\t':
			return ' '
		}
		if r < ' ' || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

func (m *Model) recomputeOffset() {
	if len(m.entries) == 0 {
		m.offset = 0
		return
	}
	if m.cursor >= len(m.entries) {
		m.cursor = len(m.entries) - 1
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
	// In rebase mode the destination indicator drives scrolling, so it stays
	// on screen as the user moves it.
	cur := m.cursor
	if m.rebaseMode {
		cur = min(max(0, m.rebaseDest), len(m.entries)-1)
	}
	if m.squashMode {
		cur = min(max(0, m.squashDest), len(m.entries)-1)
	}
	avail := m.contentHeight() - 1
	m.offset, _ = logWindow(m.entries, cur, m.offset, avail)
}

// logMoveDown advances the log cursor: if the current entry has "~" elided
// edge lines and the cursor is on the entry itself (-1), it steps onto the
// first "~" line; otherwise it advances to the next entry and resets the
// edge cursor.
func (m *Model) logMoveDown() {
	if len(m.entries) == 0 {
		return
	}
	e := &m.entries[m.cursor]
	if m.logEdgeCursor == -1 {
		for i, el := range e.EdgeLines {
			if isElidedEdgeLine(el) {
				m.logEdgeCursor = i
				m.recomputeOffset()
				return
			}
		}
	} else {
		for i := m.logEdgeCursor + 1; i < len(e.EdgeLines); i++ {
			if isElidedEdgeLine(e.EdgeLines[i]) {
				m.logEdgeCursor = i
				m.recomputeOffset()
				return
			}
		}
	}
	if m.cursor < len(m.entries)-1 {
		m.cursor++
	}
	m.logEdgeCursor = -1
	m.recomputeOffset()
}

// logMoveUp is the mirror of logMoveDown: steps back from a "~" edge line to
// the entry, or moves to the previous entry.
func (m *Model) logMoveUp() {
	if len(m.entries) == 0 {
		return
	}
	if m.logEdgeCursor >= 0 {
		e := &m.entries[m.cursor]
		for i := m.logEdgeCursor - 1; i >= 0; i-- {
			if isElidedEdgeLine(e.EdgeLines[i]) {
				m.logEdgeCursor = i
				m.recomputeOffset()
				return
			}
		}
		m.logEdgeCursor = -1
		m.recomputeOffset()
		return
	}
	if m.cursor > 0 {
		m.cursor--
	}
	m.logEdgeCursor = -1
	m.recomputeOffset()
}

// bottomBarHeight is the 1-line blank strip drawn below the help bar, coloured
// the same as the status/help bars. It prevents Ghostty from extending the last
// content line's background into the remaining terminal rows (which made the
// text-input cursor appear two lines tall).
const bottomBarHeight = 1

func (m Model) contentHeight() int {
	h := m.height - 2 - m.statusBarHeight() - m.helpBarHeight() - bottomBarHeight
	if m.suggestionsVisible() {
		h--
	}
	if h < 0 {
		h = 0
	}
	return h
}

// statusBarHeight returns the number of terminal rows the status bar occupies.
// Most states are a single row; the subcommand menus (bookmark/git/remote)
// wrap onto extra rows when the terminal is narrow.
func (m Model) statusBarHeight() int {
	switch {
	case m.bookmarkMode && m.bookmarkAction == "":
		return menuRowCount(m.width, " [bookmark mode] ", " ", m.bookmarkMenuItems())
	case m.tagMode && m.tagAction == "":
		return menuRowCount(m.width, " [tag mode] ", " ", m.tagMenuItems())
	case m.gitMode && m.remoteMode && m.remoteAction == "":
		return menuRowCount(m.width, " [git > remote] ", " ", m.remoteMenuItems())
	case m.gitMode && (m.pushMode || m.remoteMode):
		// Text-input prompts are always a single row.
		return 1
	case m.gitMode:
		return menuRowCount(m.width, " [git mode] ", " ", m.gitMenuItems())
	default:
		return 1
	}
}

// diffMaxScroll is the furthest scroll offset that still keeps the last
// screenful of the (description + status + diff) body in view.
func (m Model) diffMaxScroll() int {
	bodyTotal := m.diffHeadLen() + m.diffBodyTotal()
	bodyH := m.contentHeight() - 1 // minus the sticky title bar
	return max(0, bodyTotal-bodyH)
}

// diffBodyTotal is the number of terminal lines the diff body (below the head)
// occupies, accounting for wrapping. Falls back to 1:1 when no layout is set.
func (m Model) diffBodyTotal() int {
	if len(m.diffLayout.starts) > 0 {
		return m.diffLayout.total
	}
	return diffBodyLen(m.diffRows, m.diffRaw)
}

// rowStartTerm is the 0-based body terminal-line index of the first wrapped
// sub-line of diff row `rowIdx` (a 0-based index into diffRows / raw lines).
// Falls back to rowIdx (1:1) when no layout is set.
func (m Model) rowStartTerm(rowIdx int) int {
	if rowIdx >= 0 && rowIdx < len(m.diffLayout.starts) {
		return m.diffLayout.starts[rowIdx]
	}
	return rowIdx
}

// rowCountTerm is the number of terminal lines diff row `rowIdx` spans.
// Falls back to 1 when no layout is set.
func (m Model) rowCountTerm(rowIdx int) int {
	if rowIdx >= 0 && rowIdx < len(m.diffLayout.counts) {
		return m.diffLayout.counts[rowIdx]
	}
	return 1
}

// computeDiffLayout (re)builds the wrapped-line layout for the current diff
// body from the terminal size and content. Called on diff/raw load and on
// resize so navigation and rendering agree on where wrapped lines land. The
// height probe uses the body region below the sticky title (contentHeight()-1)
// — the same value renderDiffPanel uses — so the layout's scrollbar-width
// reservation matches what is actually drawn.
func (m *Model) computeDiffLayout() {
	bodyH := m.contentHeight() - 1
	if bodyH < 0 {
		bodyH = 0
	}
	m.diffLayout = computeDiffLayoutPure(m.width, bodyH, m.diffHeadLen(), m.diffRows, m.diffRaw, m.diffDigits, m.diffCollapsed, m.splitMode, false)
}

// diffHeadLen is the number of body rows occupied by the description header,
// status header, items, separators, and the changes label — everything above
// the first diff/raw line. The description section only appears for revision
// diffs.
func (m Model) diffHeadLen() int {
	return diffHeadLineCount(m.diffDesc, m.diffIsRevision, m.aiLoading[m.diffRev], m.diffStatus)
}

// diffBodyHeight is the number of visible rows below the sticky diff title.
func (m Model) diffBodyHeight() int {
	h := m.contentHeight() - 1
	if h < 1 {
		h = 1
	}
	return h
}

func (m Model) diffBodyRowVisible(row int) bool {
	header, lines := diffStickyHeader(m.diffLayout, m.diffRows, m.diffScrollY-m.diffHeadLen(), m.diffBodyHeight())
	if lines > 0 && row == m.diffHeadLen()+m.rowStartTerm(header) {
		return true
	}
	return row >= m.diffScrollY+lines && row < m.diffScrollY+m.diffBodyHeight()
}

// diffCursorBodyRow is the terminal body-line index of the focused line's
// first wrapped sub-line, or -1 if the diff has no chunks to navigate. With
// wrapping this is the top terminal line of the cursor's logical row so the
// scroll-follow logic keeps the row visible.
func (m Model) diffCursorBodyRow() int {
	if len(m.diffChunks) == 0 || m.diffCurChunk < 0 || m.diffCurChunk >= len(m.diffChunks) {
		return -1
	}
	cur := m.diffChunks[m.diffCurChunk]
	if m.diffCurLine < 0 || m.diffCurLine >= len(cur) {
		return -1
	}
	headLen := m.diffHeadLen()
	rowIdx := cur[m.diffCurLine] - headLen
	return headLen + m.rowStartTerm(rowIdx)
}

// diffChunkRange returns the inclusive range of body-row indices (headLen +
// rowIdx) spanned by the focused chunk, for rendering the dim extent bar.
// Chunk rows are always contiguous, so a range suffices — no set is needed.
// (-1, -1) means there is no cursor.
func (m Model) diffChunkRange() (int, int) {
	if len(m.diffChunks) == 0 || m.diffCurChunk < 0 || m.diffCurChunk >= len(m.diffChunks) {
		return -1, -1
	}
	cur := m.diffChunks[m.diffCurChunk]
	return cur[0], cur[len(cur)-1]
}

// diffClampMax keeps diffScrollY within the scrollable range.
func (m *Model) diffClampMax() {
	if m.diffScrollY < 0 {
		m.diffScrollY = 0
	}
	if mx := m.diffMaxScroll(); m.diffScrollY > mx {
		m.diffScrollY = mx
	}
}

// diffPageScroll scrolls the diff viewport by n body lines (negative = up)
// without moving the chunk cursor — keyboard counterpart to mouse-wheel
// scrolling (pgup/b/ctrl+u ↑ half page, pgdown/f/ctrl+d ↓ half page).
func (m *Model) diffPageScroll(n int) {
	m.diffScrollY += n
	m.diffClampMax()
}

// chunkTerminalSpan returns the [first, last] terminal body-line indices
// (inclusive, including the head offset) spanned by the focused chunk. Used by
// the scroll-follow logic to reason about wrapped chunk extents.
func (m Model) chunkTerminalSpan() (int, int) {
	cur := m.diffChunks[m.diffCurChunk]
	headLen := m.diffHeadLen()
	firstIdx := cur[0] - headLen
	lastIdx := cur[len(cur)-1] - headLen
	first := headLen + m.rowStartTerm(firstIdx)
	last := headLen + m.rowStartTerm(lastIdx) + m.rowCountTerm(lastIdx) - 1
	return first, last
}

// diffFollowCursor scrolls the minimum amount needed so the cursor is visible
// AND as much of the focused chunk as possible is shown.
//   - For a chunk that fits in the viewport, the whole chunk is kept visible,
//     so surrounding context (hunk header above, context lines below) stays on
//     screen too.
//   - For a chunk taller than the viewport, only the cursor line is guaranteed
//     visible — so stepping at an edge reveals exactly one new (wrapped) line.
func (m *Model) diffFollowCursor() {
	row := m.diffCursorBodyRow()
	if row < 0 {
		return
	}
	first, last := m.chunkTerminalSpan()
	h := m.diffBodyHeight()
	available := h
	if ri := diffFileHeaderForRow(m.diffRows, m.diffChunks[m.diffCurChunk][0]-m.diffHeadLen()); ri >= 0 {
		available -= min(m.rowCountTerm(ri), h-1)
	}
	if last-first+1 <= available {
		// Whole chunk fits: keep it entirely in view (scroll only if needed).
		if first < m.diffScrollY {
			m.diffScrollY = first
		}
		if last >= m.diffScrollY+h {
			m.diffScrollY = last - h + 1
		}
	} else {
		// Chunk too big: minimal reveal of the cursor line only.
		if row < m.diffScrollY {
			m.diffScrollY = row
		}
		if row >= m.diffScrollY+h {
			m.diffScrollY = row - h + 1
		}
	}
	m.diffClampMax()
	if last-first+1 <= available {
		m.diffRevealBelowSticky(first)
	} else {
		m.diffRevealBelowSticky(row)
	}
}

// diffRevealBelowSticky keeps a keyboard target out from under the pinned
// header. A target that is the pinned header itself is already visible.
func (m *Model) diffRevealBelowSticky(row int) {
	headLen := m.diffHeadLen()
	header, lines := diffStickyHeader(m.diffLayout, m.diffRows, m.diffScrollY-headLen, m.diffBodyHeight())
	if lines == 0 || row >= m.diffScrollY+lines || row == headLen+m.rowStartTerm(header) {
		return
	}
	m.diffScrollY = max(headLen+m.rowStartTerm(header), row-min(m.rowCountTerm(header), m.diffBodyHeight()-1))
	m.diffClampMax()
}

// diffCenterCursor scrolls so the cursor row sits at the vertical middle of
// the diff body. Used by the explicit cursor moves (j/k, g/G). With the "page
// ends kept in mind": at the very top the scroll clamps to 0 (the cursor
// rides near the edge, no dead space above the head), at the bottom it clamps
// to maxScroll (cursor rides near the bottom edge).
func (m *Model) diffCenterCursor() {
	row := m.diffCursorBodyRow()
	if row < 0 {
		return
	}
	m.diffScrollY = row - (m.diffBodyHeight()-1)/2
	m.diffClampMax()
	m.diffRevealBelowSticky(row)
}

// diffMoveDown advances the cursor one line (stepping within a chunk, then to
// the next chunk), keeping the cursor centered in the viewport via
// diffCenterCursor. Falls back to free line-scrolling when there are no
// chunks (e.g. raw list output). At the very bottom it free-scrolls to reveal
// trailing context.
func (m *Model) diffMoveDown() {
	if len(m.diffChunks) == 0 {
		if m.diffScrollY < m.diffMaxScroll() {
			m.diffScrollY++
		}
		return
	}
	cur := m.diffChunks[m.diffCurChunk]
	if m.diffCurLine < len(cur)-1 {
		m.diffCurLine++
		m.diffCenterCursor()
		return
	}
	if m.diffCurChunk < len(m.diffChunks)-1 {
		m.diffCurChunk++
		m.diffCurLine = 0
		m.diffCenterCursor()
		return
	}
	// Last line of the last chunk: free-scroll down to reveal trailing context.
	if m.diffScrollY < m.diffMaxScroll() {
		m.diffScrollY++
	}
}

// diffMoveUp is the upward mirror of diffMoveDown, keeping the cursor centered
// (diffCenterCursor). At the very top it free-scrolls upward to reveal the
// status section / preceding context, with the cursor resting on the first
// chunk line.
func (m *Model) diffMoveUp() {
	if len(m.diffChunks) == 0 {
		if m.diffScrollY > 0 {
			m.diffScrollY--
		}
		return
	}
	if m.diffCurLine > 0 {
		m.diffCurLine--
		m.diffCenterCursor()
		return
	}
	if m.diffCurChunk > 0 {
		m.diffCurChunk--
		m.diffCurLine = len(m.diffChunks[m.diffCurChunk]) - 1
		m.diffCenterCursor()
		return
	}
	// First line of the first chunk: free-scroll up to reveal the status header
	// and preceding context. The cursor stays put.
	if m.diffScrollY > 0 {
		m.diffScrollY--
	}
}

// diffMoveTop jumps to the first line of the first chunk, landing at the very
// top of the document (head/status section fully visible).
func (m *Model) diffMoveTop() {
	if len(m.diffChunks) == 0 {
		m.diffScrollY = 0
		return
	}
	m.diffCurChunk = 0
	m.diffCurLine = 0
	m.diffScrollY = 0
}

// diffMoveBottom jumps to the last line of the last chunk.
func (m *Model) diffMoveBottom() {
	if len(m.diffChunks) == 0 {
		m.diffScrollY = m.diffMaxScroll()
		return
	}
	m.diffCurChunk = len(m.diffChunks) - 1
	m.diffCurLine = len(m.diffChunks[m.diffCurChunk]) - 1
	m.diffCenterCursor()
}

// cursorOnFileHeader returns the row index of the file header the cursor is
// currently on, or (-1, false) if the cursor is on a diff chunk (or there are
// no navigable items).
func (m Model) cursorOnFileHeader() (int, bool) {
	if len(m.diffChunks) == 0 || m.diffCurChunk < 0 || m.diffCurChunk >= len(m.diffChunks) {
		return 0, false
	}
	cur := m.diffChunks[m.diffCurChunk]
	// File headers are single-element chunks.
	if len(cur) != 1 {
		return 0, false
	}
	headLen := m.diffHeadLen()
	rowIdx := cur[0] - headLen
	if rowIdx < 0 || rowIdx >= len(m.diffRows) {
		return 0, false
	}
	if m.diffRows[rowIdx].kind != rowFileHeader {
		return 0, false
	}
	return rowIdx, true
}

// cursorFileHeader returns the row index of the file header that owns the
// cursor's current position, whether the cursor is on the file header itself
// or on a code line within that file. Returns (-1, false) if the cursor is
// not within any file's rows.
func (m Model) cursorFileHeader() (int, bool) {
	if len(m.diffChunks) == 0 || m.diffCurChunk < 0 || m.diffCurChunk >= len(m.diffChunks) {
		return 0, false
	}
	cur := m.diffChunks[m.diffCurChunk]
	if m.diffCurLine < 0 || m.diffCurLine >= len(cur) {
		return 0, false
	}
	headLen := m.diffHeadLen()
	rowIdx := cur[m.diffCurLine] - headLen
	if rowIdx < 0 || rowIdx >= len(m.diffRows) {
		return 0, false
	}
	hdrIdx := diffFileHeaderForRow(m.diffRows, rowIdx)
	if hdrIdx < 0 {
		return 0, false
	}
	return hdrIdx, true
}

// toggleDiffCollapse flips the collapsed state of the file at fileHeaderIdx,
// then recomputes the layout and chunk cursor so navigation stays consistent.
// The cursor is kept on the toggled file header.
func (m *Model) toggleDiffCollapse(fileHeaderIdx int) {
	if fileHeaderIdx < 0 || fileHeaderIdx >= len(m.diffRows) {
		return
	}
	if m.diffRows[fileHeaderIdx].kind != rowFileHeader {
		return
	}
	path := m.diffRows[fileHeaderIdx].path
	if m.diffCollapsed == nil {
		m.diffCollapsed = map[string]bool{}
	}
	m.diffCollapsed[path] = !m.diffCollapsed[path]
	m.computeDiffLayout()
	m.diffChunks = computeDiffChunks(m.diffRows, m.diffHeadLen(), m.diffCollapsed)
	m.diffChunksHead = m.diffHeadLen()

	// Find the file header in the new chunk list and keep the cursor on it.
	headLen := m.diffHeadLen()
	targetRow := headLen + fileHeaderIdx
	found := false
	for i, chunk := range m.diffChunks {
		if len(chunk) == 1 && chunk[0] == targetRow {
			m.diffCurChunk = i
			m.diffCurLine = 0
			found = true
			break
		}
	}
	if !found {
		if len(m.diffChunks) == 0 {
			m.diffCurChunk = 0
			m.diffCurLine = 0
		} else {
			if m.diffCurChunk >= len(m.diffChunks) {
				m.diffCurChunk = len(m.diffChunks) - 1
			}
			if m.diffCurChunk < 0 {
				m.diffCurChunk = 0
			}
			if m.diffCurLine >= len(m.diffChunks[m.diffCurChunk]) {
				m.diffCurLine = len(m.diffChunks[m.diffCurChunk]) - 1
			}
			if m.diffCurLine < 0 {
				m.diffCurLine = 0
			}
		}
	}
	m.diffClampMax()
	m.diffFollowCursor()
}

// computeDiffChunks groups contiguous addition/deletion lines into chunks,
// recording each line's body-row index. File header rows are included as
// single-element navigable chunks so the cursor can land on them (for
// collapse/expand). Hunk headers and context lines break chunks. Rows inside
// collapsed files are skipped (but the collapsed file's header is kept).
func computeDiffChunks(rows []diffRow, headLen int, collapsed map[string]bool) [][]int {
	hidden := collapsedRowSet(rows, collapsed)
	var chunks [][]int
	var cur []int
	flush := func() {
		if len(cur) > 0 {
			chunks = append(chunks, cur)
			cur = nil
		}
	}
	for i, r := range rows {
		if hidden != nil && hidden[i] {
			flush()
			continue
		}
		if r.kind == rowFileHeader {
			flush()
			chunks = append(chunks, []int{headLen + i})
			continue
		}
		if r.kind == rowLine && (r.lineKind == "addition" || r.lineKind == "deletion") {
			cur = append(cur, headLen+i)
		} else {
			flush()
		}
	}
	flush()
	return chunks
}

func (m Model) selectedEntry() *vcs.LogEntry {
	if len(m.entries) == 0 || m.cursor >= len(m.entries) {
		return nil
	}
	return &m.entries[m.cursor]
}

// ── Keyboard ────────────────────────────────────────────────────────────────

// handleBootInitKey answers the two-step boot prompt: (1) initialize a repo
// here? (2) colocate with git? y advances (or initializes butter when jj is
// missing), b initializes butter, n declines (at stage 1 falling back to the
// plain boot-error screen, at stage 2 initializing without --colocate),
// q/esc quit.
func (m Model) handleBootInitKey(k string) (tea.Model, tea.Cmd) {
	switch m.bootInitStage {
	case 1:
		switch m.keys.resolve(ctxBoot, k) {
		case actYes:
			if m.bootInitJJPath == "" && m.bootInitButterPath != "" {
				m.bootInitStage = 3
				return m, m.initButterCmd()
			}
			m.bootInitStage = 2
			return m, nil
		case actButter:
			if m.bootInitButterPath == "" {
				return m, nil
			}
			m.bootInitStage = 3
			return m, m.initButterCmd()
		case actNo:
			m.bootInitStage = 0
			m.bootErr = vcs.ErrNoRepo.Error()
			return m, nil
		case actQuit, actBack:
			return m, tea.Quit
		}
	case 2:
		switch m.keys.resolve(ctxBoot, k) {
		case actYes:
			m.bootInitStage = 3
			return m, m.initRepoCmd(true)
		case actNo:
			m.bootInitStage = 3
			return m, m.initRepoCmd(false)
		case actBack:
			// Step back to the init question.
			m.bootInitStage = 1
			return m, nil
		case actQuit:
			return m, tea.Quit
		}
	}
	return m, nil
}

func (m Model) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := msg.String()

	// Force quit fires even from an unrecoverable boot error screen.
	if m.keys.resolve(ctxGlobal, k) == actForceQuit {
		return m, tea.Quit
	}

	if !m.ready {
		if m.bootInitStage > 0 {
			return m.handleBootInitKey(k)
		}
		// Boot failed (e.g. jj not in PATH). quit/back also quits so the
		// user is never trapped in the alt screen with no escape.
		if m.bootErr != "" {
			switch m.keys.resolve(ctxBoot, k) {
			case actQuit, actBack:
				return m, tea.Quit
			}
		}
		return m, nil
	}

	// The context menu captures input while open.
	if m.contextMenuOpen {
		return m.handleContextMenuKey(k)
	}

	// A pending elevation prompt captures all keys until answered.
	if m.pendingElev != nil {
		return m.handleElevKey(k)
	}

	if m.searchMode {
		return m.handleSearchKey(msg, k)
	}

	if m.bookmarkMode {
		return m.handleBookmarkKey(msg, k)
	}

	if m.tagMode {
		return m.handleTagKey(msg, k)
	}

	if m.renameMode {
		return m.handleRenameKey(msg, k)
	}

	if m.gitMode {
		return m.handleGitKey(msg, k)
	}

	if m.rebaseMode {
		return m.handleRebaseKey(k)
	}

	if m.squashMode {
		return m.handleSquashKey(k)
	}

	// The workspace manager handles its own navigation and prompts.
	if m.workspaceOpen {
		return m.handleWorkspaceKey(msg, k)
	}

	if m.timeline.open {
		return m.handleTimelineKey(k)
	}

	// The theme picker handles its own keys (including q/esc to cancel).
	if m.themeOpen {
		nm, cmd := m.handleThemeKey(k)
		return nm, cmd
	}

	// The conflict view handles its own keys (including q/esc to close).
	if m.conflictOpen {
		return m.handleConflictKey(k)
	}

	// Split mode handles its own keys (including q/esc to leave) while the
	// diff panel stays open.
	if m.splitMode {
		return m.handleSplitKey(k)
	}

	// File view handles its own keys (including q/esc to leave) per phase.
	if m.view == viewFile {
		return m.handleFileKey(msg, k)
	}

	// Global keys.
	switch m.keys.resolve(ctxGlobal, k) {
	case actQuit:
		if m.view == viewHelp {
			m.view = viewLog
			return m, nil
		}
		if m.diffOpen {
			m.diffOpen = false
			return m, nil
		}
		return m, tea.Quit
	case actHelp:
		if m.diffOpen {
			m.diffOpen = false
			return m, nil
		}
		if m.view != viewHelp {
			m.helpScrollY = 0
			m.view = viewHelp
		} else {
			m.view = viewLog
		}
		return m, nil
	}

	if m.view == viewHelp {
		return m.handleHelpKey(k), nil
	}

	// Diff panel overlays whichever view opened it (log or file).
	if m.diffOpen {
		return m.handleDiffKey(k)
	}

	return m.handleLogKey(msg, k)
}

// ── Mouse handling ──────────────────────────────────────────────────────────

// contentTopBarHeight is the number of lines above the content area (the gojo
// top bar: label row + blank row).
const contentTopBarHeight = 2

// handleMouse dispatches mouse events: wheel scrolling and click-and-drag on
// the scrollbar. The scrollbar occupies the rightmost scrollbarWidth columns of
// the content area. Each view has a 1-line title/padding row at the top of the
// content area, so the scrollbar track starts at the second content line.
func (m Model) handleMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if !m.ready {
		return m, nil
	}

	// Update hover highlighting on any mouse movement or click inside the
	// content area (the context menu has its own hover handling).
	mouse := msg.Mouse()
	m = m.updateHover(mouse.X, mouse.Y)

	// Wheel events work regardless of cursor position. They are coalesced,
	// not handled one-by-one: macOS trackpads emit them far faster than the
	// terminal can repaint during momentum scrolling.
	switch msg.(type) {
	case tea.MouseWheelMsg:
		switch mouse.Button {
		case tea.MouseWheelUp:
			return m.accumulateWheel(msg, -1)
		case tea.MouseWheelDown:
			return m.accumulateWheel(msg, 1)
		}
	case tea.MouseClickMsg:
		if mouse.Button == tea.MouseRight {
			return m.openContextMenuCmd(mouse.X, mouse.Y)
		}
	}

	if m.scrollDragging {
		switch msg.(type) {
		case tea.MouseMotionMsg:
			return m.applyScrollBarDrag(mouse.Y)
		case tea.MouseReleaseMsg:
			m.scrollDragging = false
		}
		return m, nil
	}

	// Bookmark drag: once started (press on a bookmark segment) the drag
	// captures motion/release until the button is let go. A release on a
	// different revision fires jj bookmark move.
	if m.bookmarkDrag != nil {
		switch msg.(type) {
		case tea.MouseMotionMsg:
			return m.updateBookmarkDrag(mouse.Y)
		case tea.MouseReleaseMsg:
			return m.finishBookmarkDrag(mouse.Y)
		}
		return m, nil
	}

	// Left-click in the content area selects (or activates) the row under the
	// mouse. Clicks inside the scrollbar fall through to drag handling, and
	// modal input modes (menus, elevation prompt) ignore clicks.
	if _, ok := msg.(tea.MouseClickMsg); ok && mouse.Button == tea.MouseLeft {
		// Shortcut clicks (help bar / status bar menus) work in all modes.
		if nm, cmd, ok := m.tryShortcutClick(mouse.X, mouse.Y); ok {
			return nm, cmd
		}
		if mouse.X < m.width-scrollbarWidth && !m.modalInputActive() {
			// A press on a bookmark segment starts a drag instead of
			// selecting the row.
			if name, idx, ok := m.bookmarkAtMouse(mouse.X, mouse.Y); ok {
				m.bookmarkDrag = &bookmarkDragState{
					name:      name,
					sourceIdx: idx,
					targetIdx: idx,
				}
				return m, nil
			}
			return m.handleClick(mouse.X, mouse.Y)
		}
	}

	ch := m.contentHeight()
	trackStartY := contentTopBarHeight + 1 // +1 for the view's title/padding row
	trackH := ch - 1

	// Not dragging: a press must land inside the scrollbar to start one.
	if mouse.X < m.width-scrollbarWidth || mouse.X >= m.width {
		return m, nil
	}
	if mouse.Y < trackStartY || mouse.Y >= trackStartY+trackH || trackH < 1 {
		return m, nil
	}

	switch msg.(type) {
	case tea.MouseClickMsg:
		if mouse.Button == tea.MouseLeft {
			m.scrollDragging = true
			return m.applyScrollBarDrag(mouse.Y)
		}
	case tea.MouseReleaseMsg:
		m.scrollDragging = false
	}

	return m, nil
}

// bookmarkAtMouse maps a terminal coordinate to a bookmark rendered on the
// header line under the mouse, if any. Only valid in the default log view.
func (m Model) bookmarkAtMouse(x, y int) (string, int, bool) {
	if m.diffOpen || m.view != viewLog {
		return "", 0, false
	}
	focus := m.cursor
	if m.rebaseMode {
		focus = m.rebaseDest
	}
	if m.squashMode {
		focus = m.squashDest
	}
	return bookmarkSegmentAt(m.entries, focus, m.offset, y-contentTopBarHeight, x, m.contentHeight())
}

// refAtMouse maps a terminal coordinate to a bookmark or tag rendered on the
// header line under the mouse, if any. Only valid in the default log view.
func (m Model) refAtMouse(x, y int) (string, string, int, bool) {
	if m.diffOpen || m.view != viewLog {
		return "", "", 0, false
	}
	focus := m.cursor
	if m.rebaseMode {
		focus = m.rebaseDest
	}
	if m.squashMode {
		focus = m.squashDest
	}
	return refSegmentAt(m.entries, focus, m.offset, y-contentTopBarHeight, x, m.contentHeight())
}

// updateBookmarkDrag tracks the drop target as the mouse moves during a
// bookmark drag.
func (m Model) updateBookmarkDrag(mouseY int) (tea.Model, tea.Cmd) {
	if m.bookmarkDrag == nil {
		return m, nil
	}
	if idx, ok := m.logEntryAtMouseY(mouseY); ok {
		m.bookmarkDrag.targetIdx = idx
	} else {
		m.bookmarkDrag.targetIdx = -1
	}
	return m, nil
}

// finishBookmarkDrag fires jj bookmark move when the drag ends on a different
// revision than the source, then clears the drag state.
func (m Model) finishBookmarkDrag(mouseY int) (tea.Model, tea.Cmd) {
	drag := m.bookmarkDrag
	m.bookmarkDrag = nil
	if drag == nil {
		return m, nil
	}
	if idx, ok := m.logEntryAtMouseY(mouseY); ok {
		drag.targetIdx = idx
	}
	if drag.targetIdx < 0 || drag.targetIdx == drag.sourceIdx || drag.targetIdx >= len(m.entries) {
		return m, nil
	}
	if m.runner == nil {
		return m, nil
	}
	target := m.entries[drag.targetIdx].ChangeID
	okMsg := "bookmark moved: " + drag.name + " → " + target
	return m, func() tea.Msg {
		if err := m.runner.BookmarkMove(drag.name, target); err != nil {
			if flag, reason := m.runner.DetectElevation(err.Error()); flag != "" {
				return actionDoneMsg{
					err: err,
					elev: &elevReq{
						flag:   flag,
						reason: reason,
						retry: func() tea.Cmd {
							return m.syncFnCmd(func() error { return m.runner.BookmarkMove(drag.name, target, flag) }, okMsg)
						},
					},
				}
			}
			return actionDoneMsg{err: err}
		}
		return actionDoneMsg{message: okMsg, refresh: true}
	}
}

// active view and applies it.
func (m Model) applyScrollBarDrag(mouseY int) (tea.Model, tea.Cmd) {
	ch := m.contentHeight()
	trackH := ch - 1
	if trackH < 1 {
		return m, nil
	}

	trackY := mouseY - contentTopBarHeight - 1 // 0-based within the track
	if trackY < 0 {
		trackY = 0
	}
	if trackY >= trackH {
		trackY = trackH - 1
	}

	switch {
	case m.workspaceOpen:
		if total := len(m.workspaces); total > 0 {
			m.workspaceMove(trackY * (total - 1) / max(1, trackH-1))
		}
	case m.timeline.open:
		if total := len(m.timeline.events); total > 0 {
			m.timelineMove(trackY * (total - 1) / max(1, trackH-1))
		}
	case m.themeOpen:
		if total := len(m.themes); total > 0 {
			m.themeMove(trackY * (total - 1) / max(1, trackH-1))
		}

	case m.conflictOpen:
		maxScroll := m.conflictMaxScroll()
		if maxScroll > 0 {
			m.conflict.scrollY = trackY * maxScroll / max(1, trackH-1)
		} else {
			m.conflict.scrollY = 0
		}
		m.conflictClampScroll()

	case m.diffOpen:
		maxScroll := m.diffMaxScroll()
		if maxScroll > 0 {
			m.diffScrollY = trackY * maxScroll / max(1, trackH-1)
		} else {
			m.diffScrollY = 0
		}
		m.diffClampMax()

	case m.view == viewHelp:
		maxScroll := m.helpMaxScroll(trackH)
		if maxScroll > 0 {
			m.helpScrollY = trackY * maxScroll / max(1, trackH-1)
		} else {
			m.helpScrollY = 0
		}

	case m.view == viewFile && m.fileView.phase == fileHistory:
		fv := &m.fileView
		if len(fv.hist) == 0 {
			return m, nil
		}
		var totalLines int
		for i := range fv.hist {
			totalLines += commitLines(fv.hist[i])
		}
		if totalLines <= trackH {
			return m, nil
		}
		maxLineScroll := totalLines - trackH
		targetFirstLine := trackY * maxLineScroll / max(1, trackH-1)
		idx := entryAtLine(fv.hist, targetFirstLine)
		fv.histCur = idx
		fv.histOff = idx
		m.recomputeFileHistOffset()

	case m.view == viewFile && m.fileView.phase == fileBlame:
		fv := &m.fileView
		if len(fv.lines) == 0 {
			return m, nil
		}
		// Use the cached layout (built in Update) instead of recomputing.
		bodyH := fileViewContentH(m)
		layout := fv.blameLayout
		if !fv.blameCacheValid(m.width, bodyH) {
			fv.buildBlameCache(m.width, bodyH)
			layout = fv.blameLayout
		}
		if layout.total <= bodyH {
			return m, nil
		}
		maxScroll := layout.total - bodyH
		targetTermScroll := trackY * maxScroll / max(1, trackH-1)
		// Move the cursor to the source line at the drag position so the
		// centering logic in renderFileBlame doesn't override the scroll.
		fv.cursorY = 0
		for i, s := range layout.starts {
			if s <= targetTermScroll {
				fv.cursorY = i
			} else {
				break
			}
		}

	case m.view == viewFile && m.fileView.phase == filePicker:
		return m, nil

	default:
		// Log view.
		if len(m.entries) == 0 {
			return m, nil
		}
		var totalLines int
		for i := range m.entries {
			totalLines += commitLines(m.entries[i])
		}
		if totalLines <= trackH {
			return m, nil
		}
		maxLineScroll := totalLines - trackH
		targetFirstLine := trackY * maxLineScroll / max(1, trackH-1)
		idx := entryAtLine(m.entries, targetFirstLine)
		if m.rebaseMode {
			m.rebaseDest = idx
		} else if m.squashMode {
			m.squashDest = idx
		} else {
			m.cursor = idx
		}
		m.offset = idx
		m.recomputeOffset()
	}

	return m, nil
}

// accumulateWheel records one wheel step and schedules the coalesced flush.
// The first step of a burst applies immediately so wheel scrolling feels as
// responsive as before; while a flush tick is pending, further events only
// increment the accumulator — no scroll math, no hover recompute, no visible
// state change — so the frame stays identical and the renderer repaints
// nothing for them.
func (m Model) accumulateWheel(msg tea.MouseMsg, dir int) (tea.Model, tea.Cmd) {
	mouse := msg.Mouse()
	m.wheelX, m.wheelY = mouse.X, mouse.Y
	if m.wheelPending {
		m.wheelAccum += dir
		return m, nil
	}
	m.wheelPending = true
	m.wheelStep(dir)
	return m, wheelTick()
}

// flushWheel applies all wheel steps accumulated since the last flush as one
// batch, producing a single repaint for the whole burst. It then re-anchors
// the hover highlight at the pointer position once — while scrolling, the
// content moves under a stationary pointer, so per-event hover updates during
// the burst are wasted work.
func (m Model) flushWheel() (tea.Model, tea.Cmd) {
	m.wheelPending = false
	n := m.wheelAccum
	m.wheelAccum = 0
	if n == 0 {
		return m, nil
	}
	dir := 1
	if n < 0 {
		dir, n = -1, -n
	}
	if m.themeOpen {
		// A burst that lands N themes away must preview once, not N times —
		// each theme switch restyles the whole frame, so stepping per event
		// is what made trackpad momentum scrolling crawl.
		m.themeMove(m.themeCursor + dir*n)
		return m.updateHover(m.wheelX, m.wheelY), nil
	}
	if m.workspaceOpen {
		m.workspaceMove(m.workspaceCursor + dir*n)
		return m.updateHover(m.wheelX, m.wheelY), nil
	}
	if m.timeline.open {
		m.timelineMove(m.timeline.cursor + dir*n)
		return m, nil
	}
	for ; n > 0; n-- {
		m.wheelStep(dir)
	}
	return m.updateHover(m.wheelX, m.wheelY), nil
}

// wheelStep scrolls the active view by one unit in the given direction
// (−1 = up, +1 = down). Mutates in place; flushWheel loops it for batches.
func (m *Model) wheelStep(dir int) {
	switch {
	case m.workspaceOpen:
		m.workspaceMove(m.workspaceCursor + dir)
	case m.themeOpen:
		m.themeMove(m.themeCursor + dir)

	case m.conflictOpen:
		m.conflict.scrollY += dir
		m.conflictClampScroll()

	case m.diffOpen:
		// Wheel scrolls the viewport only — the chunk cursor stays put.
		// Scroll and cursor are independent in the diff panel; the view
		// jumps back to the cursor only when the cursor itself moves
		// (j/k, click, g/G, collapse toggles).
		m.diffScrollY += dir
		m.diffClampMax()

	case m.view == viewHelp:
		contentH := m.contentHeight() - 1
		maxS := m.helpMaxScroll(contentH)
		if dir > 0 {
			m.helpScrollY = min(maxS, m.helpScrollY+1)
		} else {
			m.helpScrollY = max(0, m.helpScrollY-1)
		}

	case m.view == viewFile && m.fileView.phase == fileBlame:
		fv := &m.fileView
		if dir > 0 {
			if fv.cursorY < len(fv.lines)-1 {
				fv.cursorY++
			}
		} else {
			if fv.cursorY > 0 {
				fv.cursorY--
			}
		}

	case m.view == viewFile && m.fileView.phase == filePicker:
		fv := &m.fileView
		if dir > 0 {
			if fv.cursor < len(fv.rows)-1 {
				fv.cursor++
			}
		} else {
			if fv.cursor > 0 {
				fv.cursor--
			}
		}

	case m.view == viewFile && m.fileView.phase == fileHistory:
		fv := &m.fileView
		if dir > 0 {
			if fv.histCur < len(fv.hist)-1 {
				fv.histCur++
			}
		} else {
			if fv.histCur > 0 {
				fv.histCur--
			}
		}
		m.recomputeFileHistOffset()

	case m.searchMode:
		if dir > 0 {
			if m.searchCursor < len(m.searchResults)-1 {
				m.searchCursor++
			}
		} else {
			if m.searchCursor > 0 {
				m.searchCursor--
			}
		}

	default:
		// Log view.
		if dir > 0 {
			m.logMoveDown()
		} else {
			m.logMoveUp()
		}
	}
}

// handleElevKey handles input while an elevation prompt is on screen. 'y'
// or enter retries the failed operation with the suggested flag appended;
// anything else cancels and returns to the log view with the original error
// shown.
func (m Model) handleElevKey(k string) (tea.Model, tea.Cmd) {
	switch m.keys.resolve(ctxElev, k) {
	case actConfirm:
		req := m.pendingElev
		m.pendingElev = nil
		return m, req.retry()
	default:
		// Cancel: drop the prompt and return to the previous view.
		m.pendingElev = nil
		return m, nil
	}
}

func (m Model) handleHelpKey(k string) Model {
	contentH := m.contentHeight() - 1
	maxS := m.helpMaxScroll(contentH)
	half := max(1, contentH/2)
	switch m.keys.resolve(ctxHelp, k) {
	case actUp:
		m.helpScrollY = max(0, m.helpScrollY-1)
	case actDown:
		m.helpScrollY = min(maxS, m.helpScrollY+1)
	case actTop:
		m.helpScrollY = 0
	case actBottom:
		m.helpScrollY = maxS
	case actPageUp:
		m.helpScrollY = max(0, m.helpScrollY-half)
	case actPageDown:
		m.helpScrollY = min(maxS, m.helpScrollY+half)
	}
	return m
}

// handleFilePickerKey drives the tree-style file browser. Any typed
// character launches the inline fuzzy finder (pre-filled with that
// character) as a telescoped overlay; navigation keys move/expand the tree.
func (m Model) handleFilePickerKey(msg tea.KeyPressMsg, k string) (tea.Model, tea.Cmd) {
	fv := &m.fileView
	if fv.fzfActive {
		return m.handleFzfKey(msg, k)
	}
	if s, ok := typedAlphanumeric(msg); ok {
		if len(fv.files) == 0 {
			return m, nil
		}
		fv.fzfActive = true
		fv.fzfQuery = s
		fv.fzfCursor = 0
		fv.fzfOffset = 0
		fv.fzfFilter()
		return m, nil
	}
	switch m.keys.resolve(ctxPicker, k) {
	case actQuit:
		// Leave the file view entirely.
		m.view = viewLog
		m.fileView = fileViewState{}
		return m, nil
	case actUp:
		if fv.cursor > 0 {
			fv.cursor--
		}
		return m, nil
	case actDown:
		if fv.cursor < len(fv.rows)-1 {
			fv.cursor++
		}
		return m, nil
	case actTop:
		fv.cursor = 0
		return m, nil
	case actBottom:
		fv.cursor = len(fv.rows) - 1
		return m, nil
	case actPageUp:
		fv.cursor = max(0, fv.cursor-10)
		return m, nil
	case actPageDown:
		fv.cursor = min(len(fv.rows)-1, fv.cursor+10)
		return m, nil
	case actExpand:
		if row := fv.curRow(); row != nil && row.node.isDir {
			row.node.expanded = true
			fv.reflow()
		}
		return m, nil
	case actCollapse:
		if row := fv.curRow(); row != nil {
			if row.node.isDir && row.node.expanded {
				row.node.expanded = false
				fv.reflow()
			} else if row.depth > 0 {
				// Jump to the parent directory.
				for i := fv.cursor; i >= 0; i-- {
					if fv.rows[i].depth < row.depth {
						fv.cursor = i
						break
					}
				}
			}
		}
		return m, nil
	case actOpen:
		if row := fv.curRow(); row != nil {
			if row.node.isDir {
				row.node.expanded = !row.node.expanded
				fv.reflow()
				return m, nil
			}
			path := row.node.full
			m, tick := m.startBusy("annotating " + path + "…")
			return m, tea.Batch(tick, m.loadAnnotateCmd(path))
		}
		return m, nil
	}

	// Any typed character activates the inline fuzzy finder, pre-seeded
	// with that character.
	if s, ok := typed(msg); ok && s != "" {
		if len(fv.files) == 0 {
			return m, nil
		}
		fv.fzfActive = true
		fv.fzfQuery = s
		fv.fzfCursor = 0
		fv.fzfOffset = 0
		fv.fzfFilter()
		return m, nil
	}
	return m, nil
}

// handleFzfKey drives the inline fuzzy finder overlay. Typed characters
// append to the query; backspace removes the last character; enter opens
// the selected file; esc returns to the tree.
func (m Model) handleFzfKey(msg tea.KeyPressMsg, k string) (tea.Model, tea.Cmd) {
	fv := &m.fileView
	if s, ok := typedAlphanumeric(msg); ok {
		fv.fzfQuery += s
		fv.fzfFilter()
		return m, nil
	}
	switch m.keys.resolve(ctxFzf, k) {
	case actCancel:
		fv.fzfActive = false
		return m, nil
	case actAccept:
		if fv.fzfCursor < len(fv.fzfResults) {
			path := fv.fzfResults[fv.fzfCursor].path
			fv.fzfActive = false
			m, tick := m.startBusy("annotating " + path + "…")
			return m, tea.Batch(tick, m.loadAnnotateCmd(path))
		}
		return m, nil
	case actUp:
		if fv.fzfCursor > 0 {
			fv.fzfCursor--
		}
		return m, nil
	case actDown:
		if fv.fzfCursor < len(fv.fzfResults)-1 {
			fv.fzfCursor++
		}
		return m, nil
	case actTop:
		fv.fzfCursor = 0
		return m, nil
	case actBottom:
		fv.fzfCursor = max(0, len(fv.fzfResults)-1)
		return m, nil
	case actPageUp:
		fv.fzfCursor = max(0, fv.fzfCursor-10)
		return m, nil
	case actPageDown:
		fv.fzfCursor = min(max(0, len(fv.fzfResults)-1), fv.fzfCursor+10)
		return m, nil
	case actErase:
		fv.fzfQuery = trimLastRune(fv.fzfQuery)
		fv.fzfFilter()
		return m, nil
	case actClear:
		fv.fzfQuery = ""
		fv.fzfFilter()
		return m, nil
	}
	// Typed characters append to the query and re-filter.
	if s, ok := typed(msg); ok && s != "" {
		fv.fzfQuery += s
		fv.fzfFilter()
		return m, nil
	}
	return m, nil
}

func (m Model) handleFileBlameKey(k string) (tea.Model, tea.Cmd) {
	fv := &m.fileView
	total := len(fv.lines)
	switch m.keys.resolve(ctxBlame, k) {
	case actBack:
		// Back to the picker.
		fv.phase = filePicker
		fv.err = ""
		return m, nil
	case actUp:
		if fv.cursorY > 0 {
			fv.cursorY--
		}
		return m, nil
	case actDown:
		if fv.cursorY < total-1 {
			fv.cursorY++
		}
		return m, nil
	case actTop:
		fv.cursorY = 0
		return m, nil
	case actBottom:
		fv.cursorY = total - 1
		return m, nil
	case actPageUp:
		fv.cursorY = max(0, fv.cursorY-10)
		return m, nil
	case actPageDown:
		fv.cursorY = min(total-1, fv.cursorY+10)
		return m, nil
	case actHistory:
		// View file history (commits that touched this file).
		path := fv.path
		m, tick := m.startBusy("loading history for " + path + "…")
		return m, tea.Batch(tick, m.loadFileHistoryCmd(path))
	case actOpen:
		// Open the commit that last touched the focused line.
		if fv.cursorY >= 0 && fv.cursorY < total {
			line := fv.lines[fv.cursorY]
			return m.openRevisionDiff(line.ChangeID, line.CommitID, 0, line.Description)
		}
	}
	return m, nil
}

func (m Model) handleFileHistoryKey(k string) (tea.Model, tea.Cmd) {
	fv := &m.fileView
	switch m.keys.resolve(ctxHist, k) {
	case actBack:
		// Back to the blame view of the same file.
		fv.phase = fileBlame
		fv.err = ""
		return m, nil
	case actUp:
		if fv.histCur > 0 {
			fv.histCur--
		}
		m.recomputeFileHistOffset()
		return m, nil
	case actDown:
		if fv.histCur < len(fv.hist)-1 {
			fv.histCur++
		}
		m.recomputeFileHistOffset()
		return m, nil
	case actTop:
		fv.histCur = 0
		m.recomputeFileHistOffset()
		return m, nil
	case actBottom:
		fv.histCur = len(fv.hist) - 1
		m.recomputeFileHistOffset()
		return m, nil
	case actOpen:
		if fv.histCur >= 0 && fv.histCur < len(fv.hist) {
			e := fv.hist[fv.histCur]
			return m.openEntryDiff(e)
		}
	}
	return m, nil
}

// recomputeFileHistOffset keeps the history cursor on screen (variable-height
// commits, same windowing as the main log).
func (m *Model) recomputeFileHistOffset() {
	fv := &m.fileView
	entries := fv.hist
	if len(entries) == 0 {
		fv.histOff = 0
		return
	}
	if fv.histCur >= len(entries) {
		fv.histCur = len(entries) - 1
	}
	if fv.histCur < 0 {
		fv.histCur = 0
	}
	avail := m.contentHeight() - 1
	fv.histOff, _ = logWindow(entries, fv.histCur, fv.histOff, avail)
}

// handleDiffKey drives the diff panel navigation regardless of which view
// (log or file) opened it. Closing the diff returns to that view.
func (m Model) handleDiffKey(k string) (tea.Model, tea.Cmd) {
	switch m.keys.resolve(ctxDiff, k) {
	case actClose:
		m.diffOpen = false
	case actUp:
		m.diffMoveUp()
	case actDown:
		m.diffMoveDown()
	case actTop:
		m.diffMoveTop()
	case actBottom:
		m.diffMoveBottom()
	case actPageUp:
		m.diffPageScroll(-max(1, m.diffBodyHeight()/2))
	case actPageDown:
		m.diffPageScroll(max(1, m.diffBodyHeight()/2))
	case actCollapse:
		if fileIdx, ok := m.cursorFileHeader(); ok {
			path := m.diffRows[fileIdx].path
			if m.diffCollapsed == nil || !m.diffCollapsed[path] {
				m.toggleDiffCollapse(fileIdx)
			}
		}
	case actExpand:
		if fileIdx, ok := m.cursorFileHeader(); ok {
			path := m.diffRows[fileIdx].path
			if m.diffCollapsed != nil && m.diffCollapsed[path] {
				m.toggleDiffCollapse(fileIdx)
			}
		}
	case actConflict:
		if m.diffIsRevision && m.diffRev != "" {
			m, tick := m.startBusy("loading conflicts…")
			return m, tea.Batch(tick, m.openConflictCmd(m.diffRev, m.diffRevPrefix))
		}
		return m, nil
	case actDescribe:
		if m.diffIsRevision && m.diffRev != "" {
			changeID := m.diffRev
			if e := m.findEntryByChangeID(changeID); e != nil && e.IsImmutable {
				m.pendingElev = &elevReq{
					flag:   "--ignore-immutable",
					reason: "target is immutable",
					retry:  func() tea.Cmd { return m.describeCmd(changeID, "--ignore-immutable") },
				}
				return m, nil
			}
			return m, m.describeCmd(changeID)
		}
	case actAIDescribe:
		if m.diffIsRevision && m.diffRev != "" {
			changeID := m.diffRev
			if m.aiLoading[changeID] {
				return m, nil
			}
			m.aiLoading[changeID] = true
			m.errMsg = ""
			m.message = "AI generating message for " + changeID + "…"
			cmds := []tea.Cmd{m.aiGenerateCmd(changeID)}
			if !m.spinnerRunning {
				m.spinnerRunning = true
				cmds = append(cmds, spinnerTick())
			}
			return m, tea.Batch(cmds...)
		}
	case actNew:
		if m.diffIsRevision && m.diffRev != "" {
			rev := m.diffRev
			m, tick := m.startBusy("creating change…")
			return m, tea.Batch(tick, m.newOnRevCmd(rev))
		}
	case actSplit:
		if m.diffIsRevision && m.diffRev != "" && len(m.diffRows) > 0 {
			m.splitMode = true
			m.splitMarked = map[int]bool{}
			m.errMsg = ""
			m.message = ""
			// Split mode widens line prefixes, so wrapping changes.
			m.computeDiffLayout()
			return m, nil
		}
	case actAbsorb:
		if m.diffIsRevision && m.diffRev != "" {
			rev := m.diffRev
			r := m.runner
			return m.busyActionCmd("absorbing "+rev+"…", actionSpec{
				run:     func() error { return r.Absorb(rev) },
				okMsg:   "absorbed " + rev,
				elevate: func(flag string) func() error { return func() error { return r.Absorb(rev, flag) } },
			})
		}
	}
	return m, nil
}

// handleSplitKey drives the split-mode interaction: space toggles file/line
// selection, c confirms, q/esc cancels, and navigation keys (up/down/left/
// right/home/end) work the same as in the diff panel.
func (m Model) handleSplitKey(k string) (tea.Model, tea.Cmd) {
	switch m.keys.resolve(ctxSplit, k) {
	case actCancel:
		m.splitMode = false
		m.splitMarked = nil
		m.message = "split cancelled"
		// Back to the non-split line prefixes: restore the layout.
		m.computeDiffLayout()
		return m, nil
	case actConfirm:
		return m.execSplit()
	case actToggle:
		m.splitToggle()
		return m, nil
	case actUp:
		m.diffMoveUp()
		return m, nil
	case actDown:
		m.diffMoveDown()
		return m, nil
	case actTop:
		m.diffMoveTop()
		return m, nil
	case actBottom:
		m.diffMoveBottom()
		return m, nil
	case actPageUp:
		m.diffPageScroll(-max(1, m.diffBodyHeight()/2))
		return m, nil
	case actPageDown:
		m.diffPageScroll(max(1, m.diffBodyHeight()/2))
		return m, nil
	case actCollapse:
		if fileIdx, ok := m.cursorFileHeader(); ok {
			path := m.diffRows[fileIdx].path
			if m.diffCollapsed == nil || !m.diffCollapsed[path] {
				m.toggleDiffCollapse(fileIdx)
			}
		}
		return m, nil
	case actExpand:
		if fileIdx, ok := m.cursorFileHeader(); ok {
			path := m.diffRows[fileIdx].path
			if m.diffCollapsed != nil && m.diffCollapsed[path] {
				m.toggleDiffCollapse(fileIdx)
			}
		}
		return m, nil
	}
	return m, nil
}

// findEntryByChangeID returns the log entry matching the given change ID, or
// nil if it isn't in the current log list (e.g. a revision opened from the
// file-view blame/history that isn't among the visible log entries).
func (m Model) findEntryByChangeID(changeID string) *vcs.LogEntry {
	for i := range m.entries {
		if m.entries[i].ChangeID == changeID {
			return &m.entries[i]
		}
	}
	return nil
}

func (m Model) handleFileKey(msg tea.KeyPressMsg, k string) (tea.Model, tea.Cmd) {
	// A diff opened from the blame/history sub-view overlays the file view.
	if m.diffOpen {
		return m.handleDiffKey(k)
	}
	switch m.fileView.phase {
	case fileBlame:
		return m.handleFileBlameKey(k)
	case fileHistory:
		return m.handleFileHistoryKey(k)
	default:
		return m.handleFilePickerKey(msg, k)
	}
}

func (m Model) handleLogKey(msg tea.KeyPressMsg, k string) (tea.Model, tea.Cmd) {
	action := m.keys.resolve(ctxLog, k)

	// Any key other than navigation and enter leaves the edge-line cursor.
	switch action {
	case actUp, actDown, actOpen:
	default:
		m.logEdgeCursor = -1
	}

	switch action {
	case actUp:
		m.logMoveUp()
		return m, nil
	case actDown:
		m.logMoveDown()
		return m, nil
	case actTop:
		m.cursor = 0
		m.recomputeOffset()
		return m, nil
	case actBottom:
		m.cursor = len(m.entries) - 1
		m.recomputeOffset()
		return m, nil
	case actOpen:
		if m.logEdgeCursor >= 0 {
			return m.toggleShowAllRev()
		}
		if e := m.selectedEntry(); e != nil {
			return m.openEntryDiff(*e)
		}
		return m, nil
	case actSearch:
		if len(m.entries) == 0 {
			return m, nil
		}
		m.searchMode = true
		m.searchQuery = ""
		m.searchResults = nil
		m.searchCursor = 0
		m.searchOffset = 0
		m.errMsg = ""
		m.message = ""
		m.searchFilter()
		return m, nil
	case actDescribe:
		if e := m.selectedEntry(); e != nil {
			// The editor flow runs via ExecProcess, which attaches the terminal —
			// so jj's "is immutable" error text isn't captured and can't be
			// detected after the fact. Check the entry's immutability up front
			// and offer an elevation retry with --ignore-immutable instead.
			if e.IsImmutable {
				changeID := e.ChangeID
				m.pendingElev = &elevReq{
					flag:   "--ignore-immutable",
					reason: "target is immutable",
					retry:  func() tea.Cmd { return m.describeCmd(changeID, "--ignore-immutable") },
				}
				return m, nil
			}
			return m, m.describeCmd(e.ChangeID)
		}
		return m, nil
	case actAIDescribe:
		if e := m.selectedEntry(); e != nil {
			if m.aiLoading[e.ChangeID] {
				return m, nil
			}
			m.aiLoading[e.ChangeID] = true
			m.errMsg = ""
			m.message = "AI generating message for " + e.ChangeID + "…"
			cmds := []tea.Cmd{m.aiGenerateCmd(e.ChangeID)}
			if !m.spinnerRunning {
				m.spinnerRunning = true
				cmds = append(cmds, spinnerTick())
			}
			return m, tea.Batch(cmds...)
		}
		return m, nil
	case actEdit:
		if e := m.selectedEntry(); e != nil {
			rev := e.ChangeID
			r := m.runner
			return m.busyActionCmd("editing "+rev+"…", actionSpec{
				run:     func() error { return r.Edit(rev) },
				okMsg:   "editing " + rev,
				elevate: func(flag string) func() error { return func() error { return r.Edit(rev, flag) } },
			})
		}
		return m, nil
	case actNew:
		rev := ""
		if e := m.selectedEntry(); e != nil {
			rev = e.ChangeID
		}
		r := m.runner
		return m.busyActionCmd("creating change…", actionSpec{
			run:     func() error { return r.New(rev) },
			okMsg:   "created new change",
			elevate: func(flag string) func() error { return func() error { return r.New(rev, flag) } },
		})
	case actAbandon:
		if e := m.selectedEntry(); e != nil {
			if e.IsWorkingCopy {
				m.errMsg = "cannot abandon the working copy"
				return m, nil
			}
			// Always use the displayed version, even if divergence appeared
			// after the log was loaded.
			rev := e.CommitID
			r := m.runner
			return m.busyActionCmd("abandoning "+rev+"…", actionSpec{
				run:     func() error { return r.Abandon(rev) },
				okMsg:   "abandoned " + rev,
				elevate: func(flag string) func() error { return func() error { return r.Abandon(rev, flag) } },
			})
		}
		return m, nil
	case actAllRev:
		return m.toggleShowAllRev()
	case actConflict:
		if e := m.selectedEntry(); e != nil {
			m, tick := m.startBusy("loading conflicts…")
			return m, tea.Batch(tick, m.openConflictCmd(e.ChangeID, e.ChangeIDPrefixLen))
		}
		return m, nil
	case actBookmark:
		m.bookmarkMode = true
		m.bookmarkAction = ""
		m.bookmarkInput = ""
		m.acOriginal = nil
		m.acIdx = 0
		m.errMsg = ""
		m.message = ""
		return m, nil
	case actTag:
		m.tagMode = true
		m.tagAction = ""
		m.tagInput = ""
		m.acOriginal = nil
		m.acIdx = 0
		m.errMsg = ""
		m.message = ""
		return m, nil
	case actFiles:
		// File view: browse tracked files, open one with blame, inspect history.
		m.view = viewFile
		m.fileView = fileViewState{phase: filePicker}
		m.fileView.err = ""
		m.errMsg = ""
		m.message = ""
		m, tick := m.startBusy("listing files…")
		return m, tea.Batch(tick, m.loadFileListCmd())
	case actGit:
		m.gitMode = true
		m.errMsg = ""
		m.message = ""
		return m, nil
	case actUndo:
		r := m.runner
		return m.busySimpleCmd("undoing…", func() error { return r.Undo() }, "undone")
	case actRedo:
		r := m.runner
		return m.busySimpleCmd("redoing…", func() error { return r.Redo() }, "redone")
	case actTheme:
		return m.openThemePicker(), nil
	case actReview:
		if e := m.selectedEntry(); e != nil {
			return m.reviewCmd(*e)
		}
		return m, nil
	case actTimeline:
		if e := m.selectedEntry(); e != nil {
			return m.openTimeline(*e)
		}
		return m, nil
	case actWorkspace:
		m.workspaceOpen = true
		m.workspaceAction = ""
		m.workspaceInput = ""
		m.errMsg = ""
		m.message = ""
		m, tick := m.startBusy("loading workspaces…")
		return m, tea.Batch(tick, m.loadWorkspacesCmd())
	case actRebase:
		if len(m.entries) < 2 {
			m.errMsg = "need at least two revisions to rebase"
			return m, nil
		}
		return m.enterRebaseMode(false), nil
	case actRevert:
		return m.enterRebaseMode(true), nil
	case actSquash:
		if len(m.entries) < 2 {
			m.errMsg = "need at least two revisions to squash"
			return m, nil
		}
		if e := m.selectedEntry(); e != nil {
			m.squashMode = true
			m.squashSource = m.cursor
			// Start the destination on a neighbouring commit so it is never
			// equal to the source on entry.
			m.squashDest = m.cursor + 1
			if m.squashDest >= len(m.entries) {
				m.squashDest = m.cursor - 1
			}
			m.errMsg = ""
			m.message = ""
			m.recomputeOffset()
		}
		return m, nil
	case actAbsorb:
		if e := m.selectedEntry(); e != nil {
			rev := e.ChangeID
			r := m.runner
			return m.busyActionCmd("absorbing "+rev+"…", actionSpec{
				run:     func() error { return r.Absorb(rev) },
				okMsg:   "absorbed " + rev,
				elevate: func(flag string) func() error { return func() error { return r.Absorb(rev, flag) } },
			})
		}
		return m, nil
	}
	return m, nil
}

// handleSearchKey drives the fzf-style search overlay. Typed characters
// append to the query and re-filter; backspace removes the last character;
// ctrl+u clears the query; enter jumps the cursor to the selected result;
// navigation keys move through results; esc cancels and returns to the log.
func (m Model) handleSearchKey(msg tea.KeyPressMsg, k string) (tea.Model, tea.Cmd) {
	if s, ok := typedAlphanumeric(msg); ok {
		m.searchQuery += s
		m.searchFilter()
		return m, nil
	}
	switch m.keys.resolve(ctxSearch, k) {
	case actCancel:
		m.searchMode = false
		return m, nil
	case actAccept:
		if len(m.searchResults) > 0 && m.searchCursor >= 0 && m.searchCursor < len(m.searchResults) {
			idx := m.searchResults[m.searchCursor].entryIdx
			m.cursor = idx
			m.searchMode = false
			m.recomputeOffset()
			return m, nil
		}
		return m, nil
	case actUp:
		if m.searchCursor > 0 {
			m.searchCursor--
		}
		return m, nil
	case actDown:
		if m.searchCursor < len(m.searchResults)-1 {
			m.searchCursor++
		}
		return m, nil
	case actTop:
		m.searchCursor = 0
		return m, nil
	case actBottom:
		m.searchCursor = max(0, len(m.searchResults)-1)
		return m, nil
	case actPageUp:
		m.searchCursor = max(0, m.searchCursor-10)
		return m, nil
	case actPageDown:
		m.searchCursor = min(max(0, len(m.searchResults)-1), m.searchCursor+10)
		return m, nil
	case actErase:
		m.searchQuery = trimLastRune(m.searchQuery)
		m.searchFilter()
		return m, nil
	case actClear:
		m.searchQuery = ""
		m.searchFilter()
		return m, nil
	}
	if s, ok := typed(msg); ok && s != "" {
		m.searchQuery += s
		m.searchFilter()
		return m, nil
	}
	return m, nil
}

func (m Model) handleSquashKey(k string) (tea.Model, tea.Cmd) {
	switch m.keys.resolve(ctxSquash, k) {
	case actCancel:
		m.squashMode = false
		m.message = "squash cancelled"
		m.recomputeOffset()
		return m, nil
	case actUp:
		if m.squashDest > 0 {
			m.squashDest--
		}
		m.recomputeOffset()
		return m, nil
	case actDown:
		if m.squashDest < len(m.entries)-1 {
			m.squashDest++
		}
		m.recomputeOffset()
		return m, nil
	case actTop:
		m.squashDest = 0
		m.recomputeOffset()
		return m, nil
	case actBottom:
		m.squashDest = len(m.entries) - 1
		m.recomputeOffset()
		return m, nil
	case actConfirm:
		return m.execSquash()
	}
	return m, nil
}

func (m Model) execSquash() (tea.Model, tea.Cmd) {
	if m.squashSource < 0 || m.squashSource >= len(m.entries) ||
		m.squashDest < 0 || m.squashDest >= len(m.entries) {
		m.squashMode = false
		return m, nil
	}
	if m.squashSource == m.squashDest {
		m.errMsg = "squash source and destination are the same"
		return m, nil
	}
	from := m.entries[m.squashSource].ChangeID
	into := m.entries[m.squashDest].ChangeID
	m.squashMode = false
	return m, m.squashCmd(from, into)
}

// enterRebaseMode picks up the selected commit as the source of a rebase or,
// with revert, of a jj revert (same destination picker and placements).
func (m Model) enterRebaseMode(revert bool) Model {
	if m.selectedEntry() == nil {
		return m
	}
	m.rebaseMode = true
	m.rebaseRevert = revert
	m.rebaseSource = m.cursor
	m.rebaseSubtree = false
	m.rebasePlace = 0
	// Rebase starts the destination on a neighbouring commit so it never equals
	// the source on entry; revert prefers the working copy when it is listed
	// (which may be the source itself) and otherwise keeps that neighbour.
	m.rebaseDest = m.cursor + 1
	if m.rebaseDest >= len(m.entries) {
		m.rebaseDest = max(0, m.cursor-1)
	}
	if revert {
		for i, e := range m.entries {
			if e.IsWorkingCopy {
				m.rebaseDest = i
				break
			}
		}
	}
	m.errMsg = ""
	m.message = ""
	m.recomputeOffset()
	return m
}

func (m Model) handleRebaseKey(k string) (tea.Model, tea.Cmd) {
	switch m.keys.resolve(ctxRebase, k) {
	case actCancel:
		m.rebaseMode = false
		m.message = "rebase cancelled"
		if m.rebaseRevert {
			m.message = "revert cancelled"
		}
		m.recomputeOffset()
		return m, nil
	case actUp:
		if m.rebaseDest > 0 {
			m.rebaseDest--
		}
		m.recomputeOffset()
		return m, nil
	case actDown:
		if m.rebaseDest < len(m.entries)-1 {
			m.rebaseDest++
		}
		m.recomputeOffset()
		return m, nil
	case actTop:
		m.rebaseDest = 0
		m.recomputeOffset()
		return m, nil
	case actBottom:
		m.rebaseDest = len(m.entries) - 1
		m.recomputeOffset()
		return m, nil
	case actScope:
		m.rebaseSubtree = !m.rebaseSubtree && !m.rebaseRevert
		return m, nil
	case actPlace:
		m.rebasePlace = (m.rebasePlace + 1) % len(rebasePlaceFlags)
		return m, nil
	case actConfirm:
		return m.execRebase()
	}
	return m, nil
}

func (m Model) execRebase() (tea.Model, tea.Cmd) {
	if m.rebaseSource < 0 || m.rebaseSource >= len(m.entries) ||
		m.rebaseDest < 0 || m.rebaseDest >= len(m.entries) {
		m.rebaseMode = false
		return m, nil
	}
	src := m.entries[m.rebaseSource].ChangeID
	dest := m.entries[m.rebaseDest].ChangeID
	placeFlag := rebasePlaceFlags[m.rebasePlace]
	label := rebasePlaceLabels[m.rebasePlace]
	r := m.runner
	if !m.rebaseRevert && m.rebaseSource == m.rebaseDest {
		m.errMsg = "rebase destination is the source"
		return m, nil
	}
	srcFlag := "-r"
	if m.rebaseSubtree {
		srcFlag = "-s"
	}
	busy, done := "rebasing…", "rebased "
	run := func(extra ...string) error { return r.Rebase(srcFlag, src, placeFlag, dest, extra...) }
	if m.rebaseRevert {
		busy, done = "reverting…", "reverted "
		run = func(extra ...string) error { return r.Revert(src, placeFlag, dest, extra...) }
	}
	m.rebaseMode = false
	return m.busyActionCmd(busy, actionSpec{
		run:     func() error { return run() },
		okMsg:   done + src + " " + label + " " + dest,
		elevate: func(flag string) func() error { return func() error { return run(flag) } },
	})
}

func (m Model) handleBookmarkKey(msg tea.KeyPressMsg, k string) (tea.Model, tea.Cmd) {
	if m.bookmarkAction != "" {
		switch m.keys.resolve(ctxInput, k) {
		case actCancel:
			if m.acOriginal != nil {
				m.bookmarkInput = *m.acOriginal
				m.acOriginal = nil
				m.acIdx = 0
				return m, nil
			}
			m.bookmarkAction = ""
			m.bookmarkInput = ""
			m.acOriginal = nil
			m.acIdx = 0
			return m, nil
		case actAccept:
			action := m.bookmarkAction
			input := m.bookmarkInput
			m.acOriginal = nil
			m.acIdx = 0
			m.bookmarkMode = false
			m.bookmarkAction = ""
			m.bookmarkInput = ""
			m, tick := m.startBusy("bookmark " + action + "…")
			return m, tea.Batch(tick, m.execBookmark(action, input))
		case actComplete:
			prefix := m.bookmarkInput
			if m.acOriginal != nil {
				prefix = *m.acOriginal
			}
			filtered := filterPrefix(m.candidates(), prefix)
			if len(filtered) > 0 {
				if m.acOriginal == nil {
					orig := m.bookmarkInput
					m.acOriginal = &orig
					m.acIdx = 0
					m.bookmarkInput = filtered[0]
				} else {
					m.acIdx = (m.acIdx + 1) % len(filtered)
					m.bookmarkInput = filtered[m.acIdx]
				}
			}
			return m, nil
		case actErase:
			m.bookmarkInput = trimLastRune(m.bookmarkInput)
			m.acOriginal = nil
			m.acIdx = 0
			return m, nil
		}
		if s, ok := typed(msg); ok {
			m.bookmarkInput += s
			m.acOriginal = nil
			m.acIdx = 0
		}
		return m, nil
	}

	// Bookmark menu.
	switch action := m.keys.resolve(ctxBookmark, k); action {
	case actCancel:
		m.bookmarkMode = false
		m.acOriginal = nil
		m.acIdx = 0
		return m, nil
	case actCreate, actDelete, actForget, actMove, actRename, actSet, actTrack, actUntrack:
		m.bookmarkAction = action
		m.bookmarkInput = ""
		m.acOriginal = nil
		m.acIdx = 0
		return m, nil
	case actList:
		m.bookmarkMode = false
		m, tick := m.startBusy("loading bookmarks…")
		return m, tea.Batch(tick, m.execBookmark(actList, ""))
	}
	return m, nil
}

func (m Model) handleGitKey(msg tea.KeyPressMsg, k string) (tea.Model, tea.Cmd) {
	if m.pushMode {
		switch m.keys.resolve(ctxInput, k) {
		case actCancel:
			if m.acOriginal != nil {
				m.pushInput = *m.acOriginal
				m.acOriginal = nil
				m.acIdx = 0
				return m, nil
			}
			m.pushMode = false
			m.pushInput = ""
			return m, nil
		case actAccept:
			return m.startPush(m.pushInput)
		case actComplete:
			// Complete the bookmark name (first word; remote is free-form).
			if strings.Contains(m.pushInput, " ") {
				return m, nil
			}
			prefix := m.pushInput
			if m.acOriginal != nil {
				prefix = *m.acOriginal
			}
			filtered := filterPrefix(m.bookmarkCandidates(), prefix)
			if len(filtered) > 0 {
				if m.acOriginal == nil {
					orig := m.pushInput
					m.acOriginal = &orig
					m.acIdx = 0
					m.pushInput = filtered[0]
				} else {
					m.acIdx = (m.acIdx + 1) % len(filtered)
					m.pushInput = filtered[m.acIdx]
				}
			}
			return m, nil
		case actErase:
			m.pushInput = trimLastRune(m.pushInput)
			m.acOriginal = nil
			m.acIdx = 0
			return m, nil
		}
		if s, ok := typed(msg); ok {
			m.pushInput += s
			m.acOriginal = nil
			m.acIdx = 0
		}
		return m, nil
	}

	if m.remoteMode {
		if m.remoteAction != "" {
			switch m.keys.resolve(ctxInput, k) {
			case actCancel:
				m.remoteAction = ""
				m.remoteInput = ""
				return m, nil
			case actAccept:
				action := m.remoteAction
				input := m.remoteInput
				m.remoteMode = false
				m.remoteAction = ""
				m.remoteInput = ""
				m.gitMode = false
				m, tick := m.startBusy("remote " + action + "…")
				return m, tea.Batch(tick, m.execRemote(action, input))
			case actErase:
				m.remoteInput = trimLastRune(m.remoteInput)
				return m, nil
			}
			if s, ok := typed(msg); ok {
				m.remoteInput += s
			}
			return m, nil
		}
		// Remote menu.
		switch action := m.keys.resolve(ctxRemote, k); action {
		case actCancel:
			m.remoteMode = false
			return m, nil
		case actList:
			m.remoteMode = false
			m.gitMode = false
			m, tick := m.startBusy("loading remotes…")
			return m, tea.Batch(tick, m.execRemote(actList, ""))
		case actAdd, actRemove, actRename, actSetURL:
			m.remoteAction = action
			m.remoteInput = ""
			return m, nil
		}
		return m, nil
	}

	switch m.keys.resolve(ctxGit, k) {
	case actCancel:
		m.gitMode = false
		return m, nil
	case actFetch:
		m.gitMode = false
		r := m.runner
		return m.busyActionCmd("fetching…", actionSpec{
			run:     func() error { return r.Fetch() },
			okMsg:   "fetched",
			elevate: func(flag string) func() error { return func() error { return r.Fetch(flag) } },
		})
	case actPush:
		m.gitMode = false
		r := m.runner
		return m.busyActionCmd("pushing…", actionSpec{
			run:     func() error { return r.Push(vcs.PushOptions{}) },
			okMsg:   "pushed",
			elevate: func(flag string) func() error { return func() error { return r.Push(vcs.PushOptions{}, flag) } },
		})
	case actPushMark:
		m.pushMode = true
		m.pushInput = ""
		m.acOriginal = nil
		m.acIdx = 0
		return m, nil
	case actRemote:
		m.remoteMode = true
		m.remoteAction = ""
		m.remoteInput = ""
		return m, nil
	}
	return m, nil
}

// startPush leaves the push input and git modes and kicks off
// `jj git push [--bookmark <bm>] [--remote <r>]` for the given input
// ("<bookmark> [<remote>]"; empty input pushes with no extra flags, same as p).
func (m Model) startPush(input string) (tea.Model, tea.Cmd) {
	m.pushMode = false
	m.pushInput = ""
	m.gitMode = false
	m.acOriginal = nil
	m.acIdx = 0
	fields := strings.Fields(input)
	var opts vcs.PushOptions
	label, okMsg := "pushing", "pushed"
	if len(fields) > 0 {
		opts.Bookmark = fields[0]
		label += " " + fields[0]
		okMsg += " " + fields[0]
	}
	if len(fields) > 1 {
		opts.Remote = fields[1]
		label += " → " + fields[1]
		okMsg += " to " + fields[1]
	}
	label += "…"
	r := m.runner
	return m.busyActionCmd(label, actionSpec{
		run:   func() error { return r.Push(opts) },
		okMsg: okMsg,
		elevate: func(flag string) func() error {
			return func() error { return r.Push(opts, flag) }
		},
	})
}

func (m Model) execBookmark(action, input string) tea.Cmd {
	r := m.runner
	rev := ""
	if e := m.selectedEntry(); e != nil {
		rev = e.ChangeID
	}
	if action == actList {
		return listCmd(r.BookmarkList, "bookmark list")
	}
	// run performs the bookmark action; runElevated re-runs it with an extra
	// trailing flag for elevation retries.
	run := func(extra string) error {
		switch action {
		case actCreate:
			return r.BookmarkCreate(input, rev, extra)
		case actDelete:
			return r.BookmarkDelete(input, extra)
		case actForget:
			return r.BookmarkForget(input, extra)
		case actMove:
			return r.BookmarkMove(input, rev, extra)
		case actRename:
			parts := strings.Fields(input)
			if len(parts) < 2 {
				return errors.New("rename requires: <old> <new>")
			}
			return r.BookmarkRename(parts[0], parts[1])
		case actSet:
			return r.BookmarkSet(input, rev, extra)
		case actTrack:
			return r.BookmarkTrack(input)
		case actUntrack:
			return r.BookmarkUntrack(input)
		}
		return nil
	}
	okMsg := "bookmark " + action + ": " + input
	return func() tea.Msg {
		if err := run(""); err != nil {
			if flag, reason := m.runner.DetectElevation(err.Error()); flag != "" {
				return actionDoneMsg{
					err: err,
					elev: &elevReq{
						flag:   flag,
						reason: reason,
						retry:  func() tea.Cmd { return m.syncFnCmd(func() error { return run(flag) }, okMsg) },
					},
				}
			}
			return actionDoneMsg{err: err}
		}
		return actionDoneMsg{message: okMsg, refresh: true}
	}
}

func (m Model) handleTagKey(msg tea.KeyPressMsg, k string) (tea.Model, tea.Cmd) {
	if m.tagAction != "" {
		switch m.keys.resolve(ctxInput, k) {
		case actCancel:
			if m.acOriginal != nil {
				m.tagInput = *m.acOriginal
				m.acOriginal = nil
				m.acIdx = 0
				return m, nil
			}
			m.tagAction = ""
			m.tagInput = ""
			m.acOriginal = nil
			m.acIdx = 0
			return m, nil
		case actAccept:
			action := m.tagAction
			input := m.tagInput
			m.acOriginal = nil
			m.acIdx = 0
			m.tagMode = false
			m.tagAction = ""
			m.tagInput = ""
			m, tick := m.startBusy("tag " + action + "…")
			return m, tea.Batch(tick, m.execTag(action, input))
		case actComplete:
			prefix := m.tagInput
			if m.acOriginal != nil {
				prefix = *m.acOriginal
			}
			filtered := filterPrefix(m.candidates(), prefix)
			if len(filtered) > 0 {
				if m.acOriginal == nil {
					orig := m.tagInput
					m.acOriginal = &orig
					m.acIdx = 0
					m.tagInput = filtered[0]
				} else {
					m.acIdx = (m.acIdx + 1) % len(filtered)
					m.tagInput = filtered[m.acIdx]
				}
			}
			return m, nil
		case actErase:
			m.tagInput = trimLastRune(m.tagInput)
			m.acOriginal = nil
			m.acIdx = 0
			return m, nil
		}
		if s, ok := typed(msg); ok {
			m.tagInput += s
			m.acOriginal = nil
			m.acIdx = 0
		}
		return m, nil
	}

	// Tag menu.
	switch action := m.keys.resolve(ctxTag, k); action {
	case actCancel:
		m.tagMode = false
		m.acOriginal = nil
		m.acIdx = 0
		return m, nil
	case actSet, actMove, actDelete:
		m.tagAction = action
		m.tagInput = ""
		m.acOriginal = nil
		m.acIdx = 0
		return m, nil
	case actList:
		m.tagMode = false
		m, tick := m.startBusy("loading tags…")
		return m, tea.Batch(tick, m.execTag(actList, ""))
	case actPush:
		m.tagMode = false
		r := m.runner
		return m.busySimpleCmd("pushing tags…", func() error { return r.PushTags() }, "pushed tags")
	}
	return m, nil
}

func (m Model) execTag(action, input string) tea.Cmd {
	r := m.runner
	rev := ""
	if e := m.selectedEntry(); e != nil {
		rev = e.ChangeID
	}
	if action == actList {
		return listCmd(r.TagList, "tag list")
	}
	// run performs the tag action; runElevated re-runs it with an extra
	// trailing flag for elevation retries.
	run := func(extra string) error {
		switch action {
		case actSet:
			return r.TagSet(input, rev, extra)
		case actMove:
			return r.TagSet(input, rev, "--allow-move", extra)
		case actDelete:
			return r.TagDelete(input, extra)
		}
		return nil
	}
	okMsg := "tag " + action + ": " + input
	return func() tea.Msg {
		if err := run(""); err != nil {
			if flag, reason := m.runner.DetectElevation(err.Error()); flag != "" {
				return actionDoneMsg{
					err: err,
					elev: &elevReq{
						flag:   flag,
						reason: reason,
						retry:  func() tea.Cmd { return m.syncFnCmd(func() error { return run(flag) }, okMsg) },
					},
				}
			}
			return actionDoneMsg{err: err}
		}
		return actionDoneMsg{message: okMsg, refresh: true}
	}
}

func (m Model) handleRenameKey(msg tea.KeyPressMsg, k string) (tea.Model, tea.Cmd) {
	switch m.keys.resolve(ctxRename, k) {
	case actCancel:
		m.renameMode = false
		m.renameInput = ""
		m.renameTarget = renameRef{}
		return m, nil
	case actAccept:
		if m.renameInput == "" {
			return m, nil
		}
		target := m.renameTarget
		newName := m.renameInput
		m.renameMode = false
		m.renameInput = ""
		m.renameTarget = renameRef{}
		label := "renaming " + target.kind + "…"
		m, tick := m.startBusy(label)
		return m, tea.Batch(tick, m.execRename(target, newName))
	case actErase:
		m.renameInput = trimLastRune(m.renameInput)
		return m, nil
	}
	if s, ok := typed(msg); ok {
		m.renameInput += s
	}
	return m, nil
}

func (m Model) execRename(target renameRef, newName string) tea.Cmd {
	r := m.runner
	if target.kind == "bookmark" {
		okMsg := "renamed bookmark: " + target.oldName + " → " + newName
		return func() tea.Msg {
			if err := r.BookmarkRename(target.oldName, newName); err != nil {
				return actionDoneMsg{err: err}
			}
			return actionDoneMsg{message: okMsg, refresh: true}
		}
	}
	okMsg := "renamed tag: " + target.oldName + " → " + newName
	return func() tea.Msg {
		if err := r.TagDelete(target.oldName); err != nil {
			return actionDoneMsg{err: err}
		}
		if err := r.TagSet(newName, target.rev); err != nil {
			return actionDoneMsg{err: err}
		}
		return actionDoneMsg{message: okMsg, refresh: true}
	}
}

func (m Model) execRemote(action, input string) tea.Cmd {
	r := m.runner
	if action == actList {
		return listCmd(r.RemoteList, "remote list")
	}
	return func() tea.Msg {
		var err error
		switch action {
		case actAdd:
			parts := strings.Fields(input)
			if len(parts) < 2 {
				err = errors.New("add requires: <name> <url>")
			} else {
				err = r.RemoteAdd(parts[0], strings.Join(parts[1:], " "))
			}
		case actRemove:
			err = r.RemoteRemove(input)
		case actRename:
			parts := strings.Fields(input)
			if len(parts) < 2 {
				err = errors.New("rename requires: <old> <new>")
			} else {
				err = r.RemoteRename(parts[0], parts[1])
			}
		case actSetURL:
			parts := strings.Fields(input)
			if len(parts) < 2 {
				err = errors.New("set-url requires: <name> <url>")
			} else {
				err = r.RemoteSetURL(parts[0], strings.Join(parts[1:], " "))
			}
		}
		if err != nil {
			return actionDoneMsg{err: err}
		}
		return actionDoneMsg{message: "remote " + action + ": " + input, refresh: true}
	}
}

// ── Autocomplete helpers ────────────────────────────────────────────────────

func (m Model) candidates() []string {
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, e := range m.entries {
		for _, bm := range e.Bookmarks {
			if bm != "" && !strings.Contains(bm, "@") {
				add(bm)
			}
		}
		for _, tg := range e.Tags {
			if tg != "" && !strings.Contains(tg, "@") {
				add(tg)
			}
		}
		add(e.ChangeID)
		add(e.CommitID)
	}
	return out
}

// bookmarkCandidates lists the local (non-remote) bookmark names, deduped —
// the completable names for the custom-push input.
func (m Model) bookmarkCandidates() []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range m.entries {
		for _, bm := range e.Bookmarks {
			if bm != "" && !strings.Contains(bm, "@") && !seen[bm] {
				seen[bm] = true
				out = append(out, bm)
			}
		}
	}
	return out
}

func filterPrefix(cands []string, prefix string) []string {
	if prefix == "" {
		return cands
	}
	var out []string
	for _, c := range cands {
		if strings.HasPrefix(c, prefix) {
			out = append(out, c)
		}
	}
	return out
}

func (m Model) displaySuggestions() []string {
	if m.pushMode {
		// Complete the bookmark name only; the optional remote is free-form.
		if strings.Contains(m.pushInput, " ") {
			return nil
		}
		prefix := m.pushInput
		if m.acOriginal != nil {
			prefix = *m.acOriginal
		}
		filtered := filterPrefix(m.bookmarkCandidates(), prefix)
		if len(filtered) > 10 {
			filtered = filtered[:10]
		}
		return filtered
	}
	if m.bookmarkAction == "" && m.tagAction == "" {
		return nil
	}
	if m.bookmarkAction == "r" && strings.Contains(m.bookmarkInput, " ") {
		return nil
	}
	var prefix string
	if m.tagAction != "" {
		prefix = m.tagInput
	} else {
		prefix = m.bookmarkInput
	}
	if m.acOriginal != nil {
		prefix = *m.acOriginal
	}
	filtered := filterPrefix(m.candidates(), prefix)
	if len(filtered) > 10 {
		filtered = filtered[:10]
	}
	return filtered
}

func (m Model) suggestionsVisible() bool {
	return (m.bookmarkAction != "" || m.tagAction != "" || m.pushMode) && len(m.displaySuggestions()) > 0
}

func typed(msg tea.KeyPressMsg) (string, bool) {
	if msg.Mod.Contains(tea.ModAlt) || msg.Text == "" {
		return "", false
	}
	return msg.Text, true
}

func typedAlphanumeric(msg tea.KeyPressMsg) (string, bool) {
	s, ok := typed(msg)
	if !ok {
		return "", false
	}
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return "", false
		}
	}
	return s, true
}

func trimLastRune(s string) string {
	r := []rune(s)
	if len(r) == 0 {
		return s
	}
	return string(r[:len(r)-1])
}

// ── View ────────────────────────────────────────────────────────────────────

// renderTopBar renders the animated top bar: the Six Eyes glyph (◉) whose
// colour cycles through Gojo's energy palette, occasionally flashing the
// Infinity symbol (∞), with a traveling energy pulse along the separator.
func (m Model) renderTopBar() string {
	dp := m.cwd
	if m.home != "" && strings.HasPrefix(m.cwd, m.home) {
		dp = "~" + m.cwd[len(m.home):]
	}
	label := " ◆ gojo"
	backend := ""
	if m.runner != nil && m.runner.Backend() == vcs.Butter {
		backend = " butter"
	}
	labelW := lipgloss.Width(label + backend)
	pathW := len([]rune(dp)) + 1
	gapW := max(0, m.width-labelW-pathW-1)

	var segs []seg
	segs = append(segs, seg{text: label, fg: colPurple, bold: true, bg: colElement})
	if backend != "" {
		segs = append(segs, seg{text: backend, fg: colTextMuted, bg: colElement})
	}
	if gapW > 0 {
		segs = append(segs, seg{text: strings.Repeat(" ", gapW), bg: colElement})
	}
	segs = append(segs, seg{text: dp + " ", fg: colTextMuted, bg: colElement})

	return bgRow(m.width, colElement, segs...)
}

// bootInitLines renders the outside-a-repo boot prompt (initialize? →
// colocate? → initializing…) as full-width panel rows.
func (m Model) bootInitLines() []string {
	dir := m.bootInitDir
	if m.home != "" && strings.HasPrefix(dir, m.home) {
		dir = "~" + dir[len(m.home):]
	}
	lines := []string{
		bgRow(m.width, colPanel, seg{text: " gojo init", fg: colPurple, bold: true}),
		blankRow(m.width, colPanel),
		bgRow(m.width, colPanel, seg{text: " " + dir + " is not inside a repository.", fg: colWhite}),
	}
	if m.bootInitErr != "" {
		lines = append(lines, bgRow(m.width, colPanel, seg{text: " last attempt failed: " + m.bootInitErr, fg: colRed}))
	}
	lines = append(lines, blankRow(m.width, colPanel))
	switch m.bootInitStage {
	case 1:
		lines = append(lines, bgRow(m.width, colPanel, seg{text: " initialize a new repo here? ", fg: colYellow}))
		lines = append(lines, blankRow(m.width, colPanel))
		lines = append(lines, bgRow(m.width, colPanel, seg{text: " " + m.bootInitChoices() + "    n — no    q/esc — quit", fg: colGray}))
	case 2:
		lines = append(lines, bgRow(m.width, colPanel, seg{text: " colocate with git (--colocate)? ", fg: colYellow}))
		lines = append(lines, bgRow(m.width, colPanel, seg{text: " y — plain .git next to .jj (jj default)    n — jj-internal git store only (--no-colocate)", fg: colGray}))
		lines = append(lines, blankRow(m.width, colPanel))
		lines = append(lines, bgRow(m.width, colPanel, seg{text: " y — yes    n — no    esc — back    q — quit", fg: colGray}))
	default: // 3 — running
		lines = append(lines, bgRow(m.width, colPanel, seg{text: " initializing repo in " + dir + "…", fg: colYellow}))
	}
	return lines
}

// bootInitChoices lists the init prompt's yes options for the installed
// backends.
func (m Model) bootInitChoices() string {
	yes, butterKey := m.hk(ctxBoot, actYes), m.hk(ctxBoot, actButter)
	switch {
	case m.bootInitButterPath == "":
		return yes + " — yes"
	case m.bootInitJJPath == "":
		return yes + " — butter"
	default:
		return yes + " — jj    " + butterKey + " — butter"
	}
}

// View renders the full screen and declares the terminal capabilities gojo
// needs. All-motion mouse reporting is required for unpressed hover events.
func (m Model) View() tea.View {
	v := tea.NewView(m.viewContent())
	v.AltScreen = true
	v.ReportFocus = true
	v.MouseMode = tea.MouseModeAllMotion
	return v
}

func (m Model) viewContent() string {
	if m.width <= 0 || m.height <= 0 {
		return ""
	}
	if m.bootErr != "" {
		lines := []string{
			bgRow(m.width, colPanel, seg{text: " error: " + m.bootErr + " ", fg: colRed}),
			blankRow(m.width, colPanel),
			bgRow(m.width, colPanel, seg{text: " press q or ctrl+c to quit", fg: colGray}),
		}
		return strings.Join(padLines(lines, m.height, m.width), "\n")
	}
	if m.bootInitStage > 0 {
		lines := m.bootInitLines()
		return strings.Join(padLines(lines, m.height, m.width), "\n")
	}
	if !m.ready || (len(m.entries) == 0 && m.errMsg == "") {
		lines := []string{bgRow(m.width, colPanel, seg{text: " loading…", fg: colGray})}
		return strings.Join(padLines(lines, m.height, m.width), "\n")
	}

	var lines []string

	// Top bar (2 lines) — subtle panel surface.
	lines = append(lines, m.renderTopBar())
	lines = append(lines, blankRow(m.width, colElement))

	// Content area.
	ch := m.contentHeight()
	switch {
	case m.workspaceOpen:
		lines = append(lines, m.renderWorkspacePicker(m.width, ch)...)
	case m.timeline.open:
		lines = append(lines, m.renderTimeline(m.width, ch)...)
	case m.themeOpen:
		lines = append(lines, m.renderThemePicker(m.width, ch)...)
	case m.conflictOpen:
		lines = append(lines, m.renderConflictView(m.width, ch)...)
	case m.view == viewHelp:
		lines = append(lines, m.renderHelp(m.width, ch, m.helpScrollY)...)
	case m.diffOpen:
		sv := splitView{active: m.splitMode, marked: m.splitMarked}
		chunkFirst, chunkLast := m.diffChunkRange()
		lines = append(lines, renderDiffPanel(m.width, ch, m.diffRev, m.diffRevPrefix, m.diffLoading, m.aiLoading[m.diffRev], m.spinnerFrame, m.diffDesc, m.diffIsRevision, m.diffRows, m.diffDigits, m.diffStatus, m.diffRaw, m.diffScrollY, m.diffCursorBodyRow(), chunkFirst, chunkLast, m.diffCollapsed, sv, false, nil, &m.diffLayout, m.hover.diffRow, "  ("+m.hkN(ctxDiff, actClose, 2, " / ")+" to close) ")...)
	case m.view == viewFile:
		lines = append(lines, m.renderFileView(m.width, ch)...)
	case m.searchMode:
		lines = append(lines, m.renderSearch(m.width, ch)...)
	default:
		rb := rebaseView{
			active:  m.rebaseMode,
			source:  m.rebaseSource,
			dest:    m.rebaseDest,
			subtree: m.rebaseSubtree,
			place:   m.rebasePlace,
			revert:  m.rebaseRevert,
		}
		sq := squashView{
			active: m.squashMode,
			source: m.squashSource,
			dest:   m.squashDest,
		}
		bd := bookmarkDragView{}
		if m.bookmarkDrag != nil {
			bd = bookmarkDragView{
				active:    true,
				name:      m.bookmarkDrag.name,
				sourceIdx: m.bookmarkDrag.sourceIdx,
				destIdx:   m.bookmarkDrag.targetIdx,
			}
		}
		lines = append(lines, renderLog(m.width, ch, m.entries, m.cursor, m.offset, m.logEdgeCursor, m.aiLoading, m.spinnerFrame, rb, sq, bd, m.hover.logIdx, m.hover.logEdge, m.hover.refName, m.hover.refKind)...)
	}

	// Autocomplete suggestions.
	if m.suggestionsVisible() {
		lines = append(lines, m.renderSuggestions())
	}

	// Status bar + help bar + bottom blank strip.
	lines = append(lines, m.renderStatusBar()...)
	lines = append(lines, m.renderHelpBar()...)
	lines = append(lines, blankRow(m.width, colPanel))

	if m.contextMenuOpen {
		lines = m.renderContextMenu(lines)
	}

	return strings.Join(padLines(lines, m.height, m.width), "\n")
}

// renderFileStatusBar renders the file-view status bar. In blame phase it
// surfaces the git-blame-style info for the focused line (the commit that
// last edited it and its author).
func (m Model) renderFileStatusBar() []string {
	fv := &m.fileView
	switch fv.phase {
	case filePicker:
		if fv.fzfActive {
			text := fmt.Sprintf(" fzf · %d/%d files", len(fv.fzfResults), len(fv.files))
			return []string{bgRow(m.width, colDarkerGray, seg{text: text, fg: colGray})}
		}
		text := fmt.Sprintf(" file browser · %d files · type to fzf", len(fv.files))
		if fv.err != "" {
			text = " ✖ " + fv.err
			return []string{bgRow(m.width, colDarkerGray, seg{text: text, fg: colRed})}
		}
		return []string{bgRow(m.width, colDarkerGray, seg{text: text, fg: colGray})}
	case fileHistory:
		text := fmt.Sprintf(" history · %d commits · all()", len(fv.hist))
		if fv.err != "" {
			text = " ✖ " + fv.err
			return []string{bgRow(m.width, colDarkerGray, seg{text: text, fg: colRed})}
		}
		return []string{bgRow(m.width, colDarkerGray, seg{text: text, fg: colGray})}
	default: // fileBlame
		if fv.err != "" {
			return []string{bgRow(m.width, colDarkerGray, seg{text: " ✖ " + fv.err, fg: colRed})}
		}
		if len(fv.lines) == 0 {
			return []string{bgRow(m.width, colDarkerGray, seg{text: " " + fv.path, fg: colGray})}
		}
		cur := max(0, min(fv.cursorY, len(fv.lines)-1))
		l := fv.lines[cur]
		segs := []seg{
			{text: " blame ", fg: colGray},
			{text: l.ChangeID, fg: colPurple, bold: true},
			{text: " "},
			{text: l.CommitID, fg: colGray},
			{text: " "},
			{text: l.Author, fg: colBlue},
			{text: fmt.Sprintf("  L%d/%d", l.LineNo, len(fv.lines)), fg: colGray},
		}
		return []string{bgRow(m.width, colDarkerGray, segs...)}
	}
}

func (m Model) renderSuggestions() string {
	sugg := m.displaySuggestions()
	segs := []seg{{text: " " + m.hk(ctxInput, actComplete) + ":", fg: colBorderSubtle}}
	activeIdx := -1
	if m.acOriginal != nil {
		activeIdx = m.acIdx
	}
	for i, s := range sugg {
		color := colCyan
		if i == activeIdx {
			color = colYellow
		}
		prefix := " "
		if i > 0 {
			prefix = " · "
		}
		segs = append(segs, seg{text: prefix + s, fg: color})
	}
	return bgRow(m.width, colPanel, segs...)
}

func (m Model) renderStatusBar() []string {
	switch {
	case m.view == viewFile:
		return m.renderFileStatusBar()
	case m.workspaceOpen:
		return m.renderWorkspaceStatusBar()
	case m.themeOpen:
		var name string
		if m.themeCursor >= 0 && m.themeCursor < len(m.themes) {
			name = m.themes[m.themeCursor].Title
		}
		segs := []seg{
			{text: " [themes] ", fg: colMagenta, bold: true},
			{text: name, fg: colWhite},
			{text: "  ·  " + m.hkN(ctxTheme, actUp, 0, "/") + "/" + m.hkN(ctxTheme, actDown, 0, "/") + " preview · " +
				m.hk(ctxTheme, actApply) + " apply & save · " + m.hk(ctxTheme, actCancel) + " cancel", fg: colGray},
		}
		return []string{bgRow(m.width, colDarkerGray, segs...)}
	case m.pendingElev != nil:
		segs := []seg{
			{text: " ⚠ retry with ", fg: colYellow},
			{text: m.pendingElev.flag, fg: colYellow, bold: true},
			{text: "? (" + m.pendingElev.reason + ")  ", fg: colYellow},
			{text: m.hk(ctxElev, actConfirm) + " confirm", fg: colPurple, underline: true},
			{text: " · ", fg: colGray},
			{text: "any other key cancels", fg: colGray},
		}
		return []string{bgRow(m.width, colDarkerGray, segs...)}

	case len(m.busy) > 0:
		// Prominent spinner for in-flight background actions (push, fetch,
		// rebase, …). The most recent label leads; a count badge follows when
		// several overlap.
		label := m.busy[len(m.busy)-1]
		frame := spinnerFrames[m.spinnerFrame%len(spinnerFrames)]
		segs := []seg{
			{text: " " + frame + " ", fg: colMagenta},
			{text: label, fg: colWhite},
		}
		if n := len(m.busy); n > 1 {
			segs = append(segs, seg{text: fmt.Sprintf("  (×%d)", n), fg: colGray})
		}
		return []string{bgRow(m.width, colDarkerGray, segs...)}

	case m.bookmarkMode:
		if m.bookmarkAction != "" {
			prompts := map[string]string{
				actCreate: "create: ", actDelete: "delete: ", actForget: "forget: ",
				actMove:   "move to " + m.selChangeID() + ": ",
				actRename: "rename (old new): ",
				actSet:    "set to " + m.selChangeID() + ": ",
				actTrack:  "track: ", actUntrack: "untrack: ",
			}
			text := " [bookmark] " + prompts[m.bookmarkAction] + m.bookmarkInput + "█"
			return []string{bgRow(m.width, colDarkerGray, seg{text: text, fg: colCyan})}
		}
		return m.renderMenuRows(" [bookmark mode] ", colCyan, colPurple, m.bookmarkMenuItems())

	case m.tagMode:
		if m.tagAction != "" {
			prompts := map[string]string{
				actSet:    "set to " + m.selChangeID() + ": ",
				actMove:   "move to " + m.selChangeID() + ": ",
				actDelete: "delete: ",
			}
			text := " [tag] " + prompts[m.tagAction] + m.tagInput + "█"
			return []string{bgRow(m.width, colDarkerGray, seg{text: text, fg: colTeal})}
		}
		return m.renderMenuRows(" [tag mode] ", colTeal, colPurple, m.tagMenuItems())

	case m.renameMode:
		kindLabel := "bookmark"
		color := colCyan
		if m.renameTarget.kind == "tag" {
			kindLabel = "tag"
			color = colTeal
		}
		text := " [rename " + kindLabel + "] " + m.renameTarget.oldName + " → " + m.renameInput + "█"
		return []string{bgRow(m.width, colDarkerGray, seg{text: text, fg: color})}

	case m.gitMode:
		if m.pushMode {
			text := " [git > push] (bookmark [remote]): " + m.pushInput + "█"
			return []string{bgRow(m.width, colDarkerGray, seg{text: text, fg: colDarkOrange})}
		}
		if m.remoteMode {
			if m.remoteAction != "" {
				prompts := map[string]string{
					actAdd:    "add (name url): ",
					actRemove: "remove (name): ",
					actRename: "rename (old new): ",
					actSetURL: "set-url (name url): ",
				}
				text := " [git > remote] " + prompts[m.remoteAction] + m.remoteInput + "█"
				return []string{bgRow(m.width, colDarkerGray, seg{text: text, fg: colPink})}
			}
			return m.renderMenuRows(" [git > remote] ", colPink, colPurple, m.remoteMenuItems())
		}
		return m.renderMenuRows(" [git mode] ", colDarkOrange, colPurple, m.gitMenuItems())

	case m.conflictOpen:
		f := m.curConflictFile()
		if m.errMsg != "" {
			return []string{bgRow(m.width, colDarkerGray, seg{text: " ✖ " + m.errMsg, fg: colRed})}
		}
		segs := []seg{
			{text: " ⚡ ", fg: colYellow, bold: true},
			{text: m.conflict.rev, fg: colMagenta, bold: true},
		}
		if f == nil {
			segs = append(segs, seg{text: " · no conflicted files", fg: colGray})
			return []string{bgRow(m.width, colDarkerGray, segs...)}
		}
		segs = append(segs, seg{text: fmt.Sprintf(" · %d/%d ", m.conflict.cur+1, len(m.conflict.files)), fg: colGray})
		segs = append(segs, seg{text: f.path, fg: colCyan})
		switch {
		case f.done:
			segs = append(segs, seg{text: " · ✓ applied", fg: colGreen})
		case !f.resolvable():
			segs = append(segs, seg{text: " · ✗ not 3-way resolvable", fg: colRed})
		case len(f.conflicts) == 0:
			segs = append(segs, seg{text: " · fully auto-merged", fg: colGreen})
		default:
			if n := f.unresolved(); n > 0 {
				segs = append(segs, seg{text: fmt.Sprintf(" · %d of %d hunks open", n, len(f.conflicts)), fg: colYellow})
			} else {
				segs = append(segs, seg{text: " · all hunks picked — ⏎ apply", fg: colGreen})
			}
		}
		if m.message != "" {
			segs = append(segs, seg{text: " · " + m.message, fg: colGray})
		}
		return []string{bgRow(m.width, colDarkerGray, segs...)}

	case m.rebaseMode:
		scope := "-r"
		if m.rebaseSubtree {
			scope = "-s (+descendants)"
		}
		src, dest := "?", "?"
		if m.rebaseSource >= 0 && m.rebaseSource < len(m.entries) {
			src = m.entries[m.rebaseSource].ChangeID
		}
		if m.rebaseDest >= 0 && m.rebaseDest < len(m.entries) {
			dest = m.entries[m.rebaseDest].ChangeID
		}
		segs := []seg{{text: " [rebase] ", fg: colYellow, bold: true}, {text: scope + " ", fg: colMagenta}}
		hints := m.modeHints(ctxRebase, actScope, actPlace)
		if m.rebaseRevert {
			segs = []seg{{text: " [revert] ", fg: colYellow, bold: true}}
			hints = m.modeHints(ctxRebase, actPlace)
		}
		segs = append(segs, seg{text: src, fg: colMagenta, bold: true})
		segs = append(segs, seg{text: " " + rebasePlaceLabels[m.rebasePlace] + " ", fg: colYellow})
		segs = append(segs, seg{text: dest, fg: colMagenta, bold: true})
		segs = append(segs, seg{text: "   " + hints, fg: colGray})
		return []string{bgRow(m.width, colDarkerGray, segs...)}

	case m.squashMode:
		src, dest := "?", "?"
		if m.squashSource >= 0 && m.squashSource < len(m.entries) {
			src = m.entries[m.squashSource].ChangeID
		}
		if m.squashDest >= 0 && m.squashDest < len(m.entries) {
			dest = m.entries[m.squashDest].ChangeID
		}
		segs := []seg{{text: " [squash] ", fg: colYellow, bold: true}}
		segs = append(segs, seg{text: src, fg: colMagenta, bold: true})
		segs = append(segs, seg{text: " into ", fg: colYellow})
		segs = append(segs, seg{text: dest, fg: colMagenta, bold: true})
		segs = append(segs, seg{text: "   " + m.modeHints(ctxSquash), fg: colGray})
		return []string{bgRow(m.width, colDarkerGray, segs...)}

	case m.splitMode:
		segs := []seg{{text: " [split] ", fg: colYellow, bold: true}}
		segs = append(segs, seg{text: m.diffRev, fg: colMagenta, bold: true})
		segs = append(segs, seg{text: " · " + m.hk(ctxSplit, actToggle) + " toggle · " +
			m.hk(ctxSplit, actConfirm) + " confirm · " + m.hk(ctxSplit, actCancel) + " cancel · " +
			m.hk(ctxSplit, actUp) + "/" + m.hk(ctxSplit, actDown) + " navigate", fg: colGray})
		return []string{bgRow(m.width, colDarkerGray, segs...)}

	case m.searchMode:
		return []string{bgRow(m.width, colDarkerGray, seg{text: " " + m.hk(ctxLog, actSearch) +
			" search · type to filter · " + m.hk(ctxSearch, actAccept) + " jump · " +
			m.hk(ctxSearch, actUp) + "/" + m.hk(ctxSearch, actDown) + " navigate · " +
			m.hk(ctxSearch, actCancel) + " cancel", fg: colGray})}

	case m.errMsg != "":
		msg := expandTabs(m.errMsg)
		limit := m.width - 4
		if limit > 0 && len(msg) > limit {
			msg = msg[:limit]
		}
		return []string{bgRow(m.width, colDarkerGray, seg{text: " ✖ " + msg, fg: colRed})}

	case m.message != "":
		return []string{bgRow(m.width, colDarkerGray, seg{text: m.revsetBadge() + expandTabs(m.message), fg: colGray})}

	case len(m.statusEntries) > 0:
		return []string{bgRow(m.width, colDarkerGray, seg{text: m.revsetBadge() + fmt.Sprintf("%d changed file(s)", len(m.statusEntries)), fg: colGray})}

	default:
		return []string{bgRow(m.width, colDarkerGray, seg{text: m.revsetBadge() + "clean working copy ✓", fg: colGray})}
	}
}

// renderMenuRows renders a subcommand menu, wrapping onto extra rows when the
// terminal is too narrow to fit all items on one line.
func (m Model) renderMenuRows(prefix string, base, hl terminalColor, items [][2]string) []string {
	packed := wrapMenu(m.width, prefix, base, hl, colDarkerGray, " ", items, m.hoverShortcut)
	out := make([]string, len(packed))
	for i, row := range packed {
		out[i] = bgRow(m.width, colDarkerGray, row...)
	}
	return out
}

// revsetBadge returns a leading status-bar marker indicating the active log
// revset: "[all] " when showing every revision, otherwise a single space.
func (m Model) revsetBadge() string {
	if m.showAllRev {
		return " [all] "
	}
	return " "
}

func (m Model) selChangeID() string {
	if e := m.selectedEntry(); e != nil {
		return e.ChangeID
	}
	return ""
}

// defaultHelpBarItems is the ordered list of global shortcut hints shown in
// the bottom help bar while browsing the log (the default context).
func (m Model) defaultHelpBarItems() [][2]string {
	hk := func(action string) string { return m.hk(ctxLog, action) }
	return [][2]string{
		{m.hk(ctxLog, actOpen) + "diff", m.hk(ctxLog, actOpen)},
		{"describe", hk(actDescribe)},
		{"AI Desc", hk(actAIDescribe)},
		{"bookmark", hk(actBookmark)},
		{"tag", hk(actTag)},
		{"git", hk(actGit)},
		{"undo", hk(actUndo)},
		{"redo", hk(actRedo)},
		{"rebase", hk(actRebase)},
		{"revert", hk(actRevert)},
		{"squash", hk(actSquash)},
		{"absorb", hk(actAbsorb)},
		{"edit", hk(actEdit)},
		{"new", hk(actNew)},
		{"themes", hk(actTheme)},
		{"workspaces", hk(actWorkspace)},
		{"conflicts", hk(actConflict)},
		{"abandon", hk(actAbandon)},
		{"file", hk(actFiles)},
		{m.hk(ctxLog, actSearch) + "search", m.hk(ctxLog, actSearch)},
		{m.hk(ctxGlobal, actHelp) + "help", m.hk(ctxGlobal, actHelp)},
		{"quit", m.hk(ctxGlobal, actQuit)},
	}
}

// helpBarItems returns the shortcut hints shown in the bottom help bar for the
// current context. It returns nil when the help bar should be hidden entirely
// (e.g. subcommand modes whose key hints are already surfaced in the status
// bar), so the content area can reclaim that row.
func (m Model) helpBarItems() [][2]string {
	navPair := func(ctx string) [][2]string {
		return [][2]string{{m.hkN(ctx, actUp, 0, "/"), m.hk(ctx, actUp)}, {m.hkN(ctx, actDown, 0, "/"), m.hk(ctx, actDown)}}
	}
	switch {
	case m.workspaceOpen:
		return nil
	case m.themeOpen, m.timeline.open:
		// Keys for the picker and timeline are shown inline in their titles.
		return nil
	case m.conflictOpen:
		return [][2]string{
			{m.hk(ctxConflict, actPickLeft) + " left", m.hk(ctxConflict, actPickLeft)},
			{m.hk(ctxConflict, actPickRight) + " right", m.hk(ctxConflict, actPickRight)},
			{m.hk(ctxConflict, actPickBoth) + " both", m.hk(ctxConflict, actPickBoth)},
			{m.hk(ctxConflict, actPickUnset) + " undo", m.hk(ctxConflict, actPickUnset)},
			{m.hkN(ctxConflict, actUp, 0, "/") + " hunk↑", m.hk(ctxConflict, actUp)},
			{m.hkN(ctxConflict, actDown, 0, "/") + " hunk↓", m.hk(ctxConflict, actDown)},
			{m.hk(ctxConflict, actPrevFile) + "/" + m.hk(ctxConflict, actNextFile) + " file", m.hk(ctxConflict, actPrevFile)},
			{m.hk(ctxConflict, actApply) + " apply", m.hk(ctxConflict, actApply)},
			{m.hk(ctxConflict, actClose) + " abort", m.hk(ctxConflict, actClose)},
		}
	case m.splitMode:
		return [][2]string{
			{m.hk(ctxSplit, actToggle) + " toggle", m.hk(ctxSplit, actToggle)},
			{m.hk(ctxSplit, actConfirm) + " confirm", m.hk(ctxSplit, actConfirm)},
			{m.hk(ctxSplit, actCancel) + " cancel", m.hk(ctxSplit, actCancel)},
			{m.hkN(ctxSplit, actUp, 0, "/") + " chunk↑", m.hk(ctxSplit, actUp)},
			{m.hkN(ctxSplit, actDown, 0, "/") + " chunk↓", m.hk(ctxSplit, actDown)},
			{m.hk(ctxSplit, actTop) + " top", m.hk(ctxSplit, actTop)},
			{m.hk(ctxSplit, actBottom) + " bot", m.hk(ctxSplit, actBottom)},
			{m.hk(ctxSplit, actCollapse) + "/" + m.hk(ctxSplit, actExpand) + " fold", m.hk(ctxSplit, actCollapse)},
		}
	case m.diffOpen:
		var items [][2]string
		if closeKeys := m.keys.keys(ctxDiff, actClose); len(closeKeys) > 0 {
			items = append(items, [2]string{prettyKey(closeKeys[0]) + " close", prettyKey(closeKeys[0])})
		}
		items = append(items,
			[2]string{m.hkN(ctxDiff, actUp, 0, "/") + " chunk↑", m.hk(ctxDiff, actUp)},
			[2]string{m.hkN(ctxDiff, actDown, 0, "/") + " chunk↓", m.hk(ctxDiff, actDown)},
			[2]string{m.hk(ctxDiff, actTop) + " top", m.hk(ctxDiff, actTop)},
			[2]string{m.hk(ctxDiff, actBottom) + " bot", m.hk(ctxDiff, actBottom)},
			[2]string{m.hk(ctxDiff, actCollapse) + "/" + m.hk(ctxDiff, actExpand) + " fold", m.hk(ctxDiff, actCollapse)},
			[2]string{"describe", m.hk(ctxDiff, actDescribe)},
			[2]string{"AI Desc", m.hk(ctxDiff, actAIDescribe)},
			[2]string{"new", m.hk(ctxDiff, actNew)},
			[2]string{"split", m.hk(ctxDiff, actSplit)},
			[2]string{"absorb", m.hk(ctxDiff, actAbsorb)},
		)
		if closeKeys := m.keys.keys(ctxDiff, actClose); len(closeKeys) > 1 {
			items = append(items, [2]string{prettyKey(closeKeys[1]) + " close", prettyKey(closeKeys[1])})
		}
		return items
	case m.view == viewFile:
		switch m.fileView.phase {
		case fileBlame:
			items := navPair(ctxBlame)
			items = append(items,
				[2]string{m.hk(ctxBlame, actTop) + "/" + m.hk(ctxBlame, actBottom) + " top/bot", m.hk(ctxBlame, actTop)},
				[2]string{"history", m.hk(ctxBlame, actHistory)},
				[2]string{"open commit", m.hk(ctxBlame, actOpen)},
				[2]string{"back", m.hkN(ctxBlame, actBack, 2, "/")},
			)
			return items
		case fileHistory:
			items := navPair(ctxHist)
			items = append(items,
				[2]string{"open commit", m.hk(ctxHist, actOpen)},
				[2]string{"back", m.hkN(ctxHist, actBack, 2, "/")},
			)
			return items
		default:
			if m.fileView.fzfActive {
				return [][2]string{
					{"type", "filter"}, {m.hk(ctxFzf, actErase) + " del", m.hkRaw(ctxFzf, actErase)},
					{m.hk(ctxFzf, actAccept) + " open", m.hk(ctxFzf, actAccept)},
					{m.hkN(ctxFzf, actUp, 0, "/") + " " + m.hkN(ctxFzf, actDown, 0, "/"), "nav"},
					{m.hk(ctxFzf, actCancel) + " back", m.hk(ctxFzf, actCancel)},
				}
			}
			items := navPair(ctxPicker)
			items = append(items,
				[2]string{m.hk(ctxPicker, actOpen) + "/" + m.hk(ctxPicker, actExpand) + " open", m.hk(ctxPicker, actOpen)},
				[2]string{m.hk(ctxPicker, actCollapse) + " collapse", m.hk(ctxPicker, actCollapse)},
				[2]string{"type→fzf", "f"},
				[2]string{"quit", m.hkLast(ctxPicker, actQuit)},
			)
			return items
		}
	case m.view == viewHelp:
		items := navPair(ctxHelp)
		items = append(items, [2]string{m.hk(ctxGlobal, actHelp) + "/" + m.hk(ctxGlobal, actQuit) + " close", m.hk(ctxGlobal, actHelp)})
		return items
	case m.searchMode:
		return [][2]string{
			{"type", "filter"}, {m.hk(ctxSearch, actErase) + " del", m.hkRaw(ctxSearch, actErase)},
			{m.hk(ctxSearch, actAccept) + " jump", m.hk(ctxSearch, actAccept)},
			{m.hk(ctxSearch, actUp) + "/" + m.hk(ctxSearch, actDown) + " nav", m.hk(ctxSearch, actUp)},
			{m.hk(ctxSearch, actClear) + " clear", m.hkRaw(ctxSearch, actClear)},
			{m.hk(ctxSearch, actCancel) + " cancel", m.hk(ctxSearch, actCancel)},
		}
	case m.rebaseMode, m.squashMode,
		m.bookmarkMode, m.tagMode, m.renameMode, m.gitMode:
		// Keys for these modes are shown inline in the status bar.
		return nil
	default:
		return m.defaultHelpBarItems()
	}
}

// Menu item lists for the status-bar subcommand menus. Each entry is
// {label, key}; "cancel" is folded in so it wraps with the rest. Keys are
// resolved from the configured keymap so hints and clicks follow the user's
// bindings.
func (m Model) bookmarkMenuItems() [][2]string {
	hk := func(action string) string { return m.hk(ctxBookmark, action) }
	return [][2]string{
		{"create", hk(actCreate)}, {"delete", hk(actDelete)}, {"forget", hk(actForget)},
		{"list", hk(actList)}, {"move", hk(actMove)}, {"rename", hk(actRename)},
		{"set", hk(actSet)}, {"track", hk(actTrack)}, {"untrack", hk(actUntrack)},
		{"cancel", hk(actCancel)},
	}
}

func (m Model) gitMenuItems() [][2]string {
	hk := func(action string) string { return m.hk(ctxGit, action) }
	return [][2]string{
		{"fetch", hk(actFetch)}, {"push", hk(actPush)}, {"Push bookmark", hk(actPushMark)}, {"remote", hk(actRemote)},
		{"cancel", hk(actCancel)},
	}
}

func (m Model) remoteMenuItems() [][2]string {
	hk := func(action string) string { return m.hk(ctxRemote, action) }
	return [][2]string{
		{"add", hk(actAdd)}, {"list", hk(actList)}, {"remove", hk(actRemove)},
		{"rename", hk(actRename)}, {"set-url", hk(actSetURL)},
		{"cancel", hk(actCancel)},
	}
}

func (m Model) tagMenuItems() [][2]string {
	hk := func(action string) string { return m.hk(ctxTag, action) }
	return [][2]string{
		{"set", hk(actSet)}, {"move", hk(actMove)}, {"delete", hk(actDelete)},
		{"list", hk(actList)}, {"push", hk(actPush)},
		{"cancel", hk(actCancel)},
	}
}

// wrapMenu greedily packs highlightable menu items into rows no wider than
// width, returning the segment slices per row. The first row is prefixed with
// `prefix`; every subsequent (wrapped) row begins with a single leading space.
// Items are separated by `sep`. base colors the item text, hl colors (and
// underlines) the matched key substring. When an item's key matches hoverKey
// and barBg is non-nil, the item's fg/bg are inverted (bg becomes base, fg
// becomes barBg) so it reads as a hovered button. A lone item wider than the
// terminal is allowed to overflow and is clipped by the caller.
func wrapMenu(width int, prefix string, base, hl, barBg terminalColor, sep string, items [][2]string, hoverKey string) [][]seg {
	if width <= 1 {
		return [][]seg{{}}
	}
	prefixW := lipgloss.Width(prefix)
	var rows [][]seg
	// cur is the in-progress row's segments; curW its visible width; hasItem
	// whether an item has already been placed on cur (so a separator is needed
	// before the next one).
	cur := []seg{{text: prefix, fg: base}}
	curW := prefixW
	hasItem := false
	for _, it := range items {
		itemW := lipgloss.Width(it[0])
		addW := itemW
		if hasItem {
			addW += len(sep)
		}
		// Flush when the item won't fit — but only if cur already holds an item;
		// otherwise the item alone is wider than the terminal and we let it
		// overflow (clipped) rather than emitting an empty row.
		if curW+addW > width && hasItem {
			rows = append(rows, cur)
			cur = []seg{{text: " ", fg: base}}
			curW = 1
			hasItem = false
			addW = itemW
		}
		if hasItem {
			cur = append(cur, seg{text: sep, fg: base})
			curW += len(sep)
		}
		// On hover, invert fg/bg so the item reads as a pressed button.
		itemBase := base
		itemHl := hl
		var itemBg terminalColor
		if it[1] == hoverKey && barBg != nil {
			itemBase, itemBg = barBg, base
			itemHl = barBg
		}
		cur = append(cur, hlSegs([][2]string{it}, itemBase, itemHl, "", itemBg)...)
		curW += itemW
		hasItem = true
	}
	rows = append(rows, cur)
	return rows
}

// helpBarHeight returns the number of terminal rows the wrapped help bar
// needs at the current width. Returns 0 when the help bar is hidden for the
// active context.
func (m Model) helpBarHeight() int {
	items := m.helpBarItems()
	if items == nil {
		return 0
	}
	return menuRowCount(m.width, " ", "  ", items)
}

// menuRowCount is the number of wrapped rows wrapMenu would produce for the
// same inputs, computed arithmetically (no segment building). It must mirror
// wrapMenu's greedy packing exactly — call sites like contentHeight depend on
// the two agreeing.
func menuRowCount(width int, prefix, sep string, items [][2]string) int {
	if width <= 1 {
		return 1
	}
	curW := lipgloss.Width(prefix)
	rows := 1
	hasItem := false
	for _, it := range items {
		itemW := lipgloss.Width(it[0])
		addW := itemW
		if hasItem {
			addW += len(sep)
		}
		if curW+addW > width && hasItem {
			rows++
			curW = 1
			hasItem = false
		}
		if hasItem {
			curW += len(sep)
		}
		curW += itemW
		hasItem = true
	}
	return rows
}

// renderHelpBar renders the context-specific shortcut hints, wrapping onto
// extra rows when the terminal is too narrow to fit them all on one line.
func (m Model) renderHelpBar() []string {
	items := m.helpBarItems()
	if items == nil {
		return nil
	}
	packed := wrapMenu(m.width, " ", colTextMuted, colPurple, colPanel, "  ", items, m.hoverShortcut)
	out := make([]string, len(packed))
	for i, row := range packed {
		out[i] = bgRow(m.width, colPanel, row...)
	}
	return out
}

func hlSegs(items [][2]string, base, hlc terminalColor, sep string, bg terminalColor) []seg {
	var out []seg
	for i, it := range items {
		text, match := it[0], it[1]
		idx := strings.Index(text, match)
		if idx < 0 {
			out = append(out, seg{text: text, fg: base, bg: bg})
		} else {
			if idx > 0 {
				out = append(out, seg{text: text[:idx], fg: base, bg: bg})
			}
			out = append(out, seg{text: match, fg: hlc, underline: true, bg: bg})
			if idx+len(match) < len(text) {
				out = append(out, seg{text: text[idx+len(match):], fg: base, bg: bg})
			}
		}
		if i < len(items)-1 {
			out = append(out, seg{text: sep, fg: base, bg: bg})
		}
	}
	return out
}
