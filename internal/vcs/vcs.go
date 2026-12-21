// Package vcs defines what gojo needs from a version control backend: the
// Repo interface, the data it returns, and repository discovery. Backends
// (internal/jj, internal/butter) implement Repo independently of each other.
package vcs

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
)

// Backend names a version control system.
type Backend string

const (
	JJ     Backend = "jj"
	Butter Backend = "butter"
)

// ErrNoRepo signals that no enclosing repository was found. Callers can
// branch on it with errors.Is.
var ErrNoRepo = errors.New("no .jj or .butter directory found")

// ErrUnsupported marks an operation the repository's backend can't perform.
var ErrUnsupported = errors.New("not supported")

// FindRoot returns the nearest directory at or above dir holding a .jj or
// .butter directory, and which backend it uses. jj wins when a directory
// holds both.
func FindRoot(dir string) (string, Backend, error) {
	for {
		for _, b := range []Backend{JJ, Butter} {
			if info, err := os.Stat(filepath.Join(dir, "."+string(b))); err == nil && info.IsDir() {
				return dir, b, nil
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", "", ErrNoRepo
		}
		dir = parent
	}
}

// LogEntry is one commit in the log, plus the surrounding graph rendering.
type LogEntry struct {
	ChangeID          string
	ChangeIDPrefixLen int
	CommitID          string
	CommitIDPrefixLen int
	Authors           string
	Date              string
	Subject           string
	Bookmarks         []string
	Tags              []string
	Workspaces        []string
	IsWorkingCopy     bool
	IsImmutable       bool
	IsDivergent       bool
	HasConflict       bool
	// Reviewers lists who signed a review of the commit's changes, for
	// backends that record reviews.
	Reviewers    []string
	HeaderPrefix string
	BodyPrefix   string
	EdgeLines    []string
}

// StatusKind enumerates working-copy / diff file statuses.
type StatusKind int

const (
	StatusModified StatusKind = iota
	StatusAdded
	StatusRemoved
	StatusConflicted
)

// StatusEntry is a single changed file.
type StatusEntry struct {
	Path   string
	Status StatusKind
}

// Workspace is a working copy attached to the repository. Root is empty when
// the backend knows the workspace name but its directory no longer resolves.
type Workspace struct {
	Name     string `json:"name"`
	Root     string `json:"root"`
	ChangeID string `json:"change_id"`
	CommitID string `json:"commit_id"`
}

// AnnotateLine is one line of a file plus the commit that last touched it.
type AnnotateLine struct {
	ChangeID    string
	CommitID    string
	Author      string
	LineNo      int
	Description string // first line of the commit message (may be empty)
	Text        string
}

// ConflictEntry is one conflicted path.
type ConflictEntry struct {
	Path string
	// Sides is the conflict arity (2 for a normal two-sided conflict).
	// Only 2-sided conflicts can be fed to a merge tool.
	Sides int
}

// ConflictSides holds the three full file versions of a two-sided conflict.
type ConflictSides struct {
	Left  string
	Base  string
	Right string
}

// PushOptions selects what Push sends. Empty fields use the backend's
// defaults.
type PushOptions struct {
	Bookmark string
	Tag      string
	Remote   string
}

// Repo is a repository driven through its backend's CLI. Revisions are
// strings the backend resolves (change IDs, commit IDs, "@"). Methods taking
// extra accept the elevation flags DetectElevation suggested, for retries.
// Operations the backend lacks return an error wrapping ErrUnsupported.
type Repo interface {
	Backend() Backend
	// Root is the repository (or workspace) directory.
	Root() string
	// AtRoot returns a Repo of the same backend for another workspace root.
	AtRoot(root string) Repo
	// DetectElevation recognizes an error a flag would overcome, such as
	// jj's immutable-commit refusal, and returns that flag and a reason.
	DetectElevation(errText string) (flag, reason string)

	Log(limit int) ([]LogEntry, error)
	LogRevset(revset string, limit int) ([]LogEntry, error)
	WorkingCopyEntry() (*LogEntry, error)
	CommitID(rev string) (string, error)
	ParentCommit(rev string) (string, error)
	Description(rev string) (string, error)
	Status() ([]StatusEntry, error)
	Diff(rev string) (string, error)
	DiffSummary(rev string) ([]StatusEntry, error)

	FileShow(rev, path string) (string, error)
	FileList() ([]string, error)
	FileAnnotate(path, rev string) ([]AnnotateLine, error)
	FileLog(path, revset string, limit int) ([]LogEntry, error)
	ImageFile(rev, path string) ([]byte, error)
	ImageParent(rev string) (string, error)

	Describe(rev, message string, extra ...string) error
	// DescribeCommand returns a command that edits rev's description in
	// $EDITOR, to run with the terminal attached.
	DescribeCommand(rev string, extra ...string) (*exec.Cmd, error)
	// SquashCommand returns a command that folds from into into, to run with
	// the terminal attached (it may open $EDITOR to combine descriptions).
	SquashCommand(from, into string) (*exec.Cmd, error)
	Edit(rev string, extra ...string) error
	New(rev string, extra ...string) error
	Abandon(rev string, extra ...string) error
	Absorb(from string, extra ...string) error
	// Rebase and Revert take jj's selector flags: srcFlag "-r" or "-s",
	// placeFlag "--onto", "--insert-after" or "--insert-before".
	Rebase(srcFlag, src, placeFlag, dest string, extra ...string) error
	Revert(src, placeFlag, dest string, extra ...string) error
	SplitPaths(rev string, paths []string, extra ...string) (string, error)
	SplitInteractive(rev, toolPath, intermediateDir string, oldPaths []string, extra ...string) (string, error)
	Undo() error
	Redo() error

	Conflicts(rev string) ([]ConflictEntry, error)
	FetchConflictSides(rev, path string) (ConflictSides, error)
	Resolve(rev, path, resolved string, extra ...string) error

	WorkspaceList() ([]Workspace, error)
	WorkspaceAdd(destination, name string, revisions ...string) error
	WorkspaceForget(names ...string) error
	WorkspaceRename(name string) error
	// WorkspaceUpdateStale refreshes a workspace whose working copy another
	// workspace's operation rewrote.
	WorkspaceUpdateStale() error

	BookmarkList() (string, error)
	BookmarkCreate(name, rev string, extra ...string) error
	BookmarkSet(name, rev string, extra ...string) error
	BookmarkMove(name, rev string, extra ...string) error
	BookmarkRename(oldName, newName string) error
	BookmarkDelete(name string, extra ...string) error
	BookmarkForget(name string, extra ...string) error
	BookmarkTrack(name string) error
	BookmarkUntrack(name string) error

	TagList() (string, error)
	TagSet(name, rev string, extra ...string) error
	TagDelete(name string, extra ...string) error

	Fetch(extra ...string) error
	Push(opts PushOptions, extra ...string) error
	PushTags() error
	RemoteList() (string, error)
	RemoteAdd(name, url string) error
	RemoteRemove(name string) error
	RemoteRename(oldName, newName string) error
	RemoteSetURL(name, url string) error
}

// Reviewer is a Repo whose backend signs reviews of commits.
type Reviewer interface {
	// ReviewCommand returns a command that signs a review of rev, to run
	// with the terminal attached: signing can ask for a security key or a
	// password.
	ReviewCommand(rev string) *exec.Cmd
}

// TimelineEvent is one event in a change's timeline: a prompt, reply, tool
// call, edit, marker, summary, or a reviewer's redaction or unredaction.
type TimelineEvent struct {
	// Index numbers the event in its timeline, from zero.
	Index int
	Date  string
	Actor string
	// Kind is "prompt", "reply", "tool", "edit", "marker", "summary",
	// "redaction", or "unredaction".
	Kind  string
	Text  string
	Tool  string
	Files []TimelineFile
	// Redacted lists the rule of each secret hidden from Text, in order.
	Redacted []string
	// RemovedBy names the reviewer who removed the event's text.
	RemovedBy string
}

// TimelineFile is a file an edit event changed.
type TimelineFile struct {
	Path   string
	Status StatusKind
}

// Timelines is a Repo whose backend records what agents did to make each
// change.
type Timelines interface {
	Timeline(rev string) ([]TimelineEvent, error)
	// RedactCommand returns a command that removes an event's text, signed
	// by a reviewer, to run with the terminal attached.
	RedactCommand(rev string, event int) *exec.Cmd
	// UnredactCommand returns a command that shows a secret rule found in
	// an event, signed by a reviewer. It asks which when there are several.
	UnredactCommand(rev string, event int, rule string) *exec.Cmd
}
