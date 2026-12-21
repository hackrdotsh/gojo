// Package butter implements vcs.Repo with the butter CLI
// (https://github.com/toastydotsh/butter): command execution and parsing of
// its output. Operations butter has no command for return an error wrapping
// vcs.ErrUnsupported.
package butter

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"gojo/internal/vcs"
)

// Repo runs butter commands in a repository (or workspace) directory.
type Repo struct {
	path string
	root string
}

var (
	_ vcs.Repo      = (*Repo)(nil)
	_ vcs.Reviewer  = (*Repo)(nil)
	_ vcs.Timelines = (*Repo)(nil)
)

// New returns a Repo that runs the butter binary at path in root.
func New(path, root string) *Repo {
	return &Repo{path: path, root: root}
}

// Init creates a butter repository in dir.
func Init(butterPath, dir string) error {
	_, err := New(butterPath, dir).run("init", dir)
	return err
}

func (r *Repo) run(args ...string) (string, error) {
	cmd := exec.Command(r.path, args...)
	cmd.Dir = r.root
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimPrefix(strings.TrimSpace(stderr.String()), "error: ")
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("butter %s: %s", strings.Join(args, " "), msg)
	}
	return stdout.String(), nil
}

func (r *Repo) exec(args ...string) error {
	_, err := r.run(args...)
	return err
}

func unsupported(op string) error {
	return fmt.Errorf("butter: %s is %w", op, vcs.ErrUnsupported)
}

func (r *Repo) Backend() vcs.Backend { return vcs.Butter }

func (r *Repo) Root() string { return r.root }

func (r *Repo) AtRoot(root string) vcs.Repo { return New(r.path, root) }

// DetectElevation recognizes butter's refusal to rewrite a commit a remote's
// bookmark is on or above.
func (r *Repo) DetectElevation(errText string) (flag, reason string) {
	if strings.Contains(errText, "--ignore-immutable") {
		return "--ignore-immutable", "commit is published"
	}
	return "", ""
}

// command builds a butter invocation that runs with the terminal attached.
func (r *Repo) command(args ...string) *exec.Cmd {
	cmd := exec.Command(r.path, args...)
	cmd.Dir = r.root
	return cmd
}

// ── History ─────────────────────────────────────────────────────────────────

// logCommits runs `butter log --json` with args.
func (r *Repo) logCommits(args ...string) ([]Commit, error) {
	out, err := r.run(append([]string{"log", "--json"}, args...)...)
	if err != nil {
		if strings.Contains(err.Error(), "unexpected argument '--json'") {
			return nil, errors.New("gojo needs a newer butter: this one's log doesn't take --json")
		}
		return nil, err
	}
	return ParseLog(out)
}

// Log returns butter's default log: commits off the trunk, the trunk, and
// where they branch off it, newest first. A non-positive limit uses butter's
// own default.
func (r *Repo) Log(limit int) ([]vcs.LogEntry, error) {
	var args []string
	if limit > 0 {
		args = append(args, "-n", fmt.Sprint(limit))
	}
	commits, err := r.logCommits(args...)
	if err != nil {
		return nil, err
	}
	return LogEntries(commits), nil
}

// LogRevset lists every commit when revset is "all()", and butter's
// default log otherwise: butter has no revset language.
func (r *Repo) LogRevset(revset string, limit int) ([]vcs.LogEntry, error) {
	if revset != "all()" {
		return r.Log(limit)
	}
	commits, err := r.logCommits("--all")
	if err != nil {
		return nil, err
	}
	if limit > 0 && len(commits) > limit {
		commits = commits[:limit]
	}
	return LogEntries(commits), nil
}

// find resolves rev ("@", "root", or a change or commit ID prefix) against
// every commit.
func (r *Repo) find(rev string) (*Commit, error) {
	commits, err := r.logCommits("--all")
	if err != nil {
		return nil, err
	}
	var matches []Commit
	for _, c := range commits {
		switch rev {
		case "@":
			if c.WorkingCopy {
				matches = append(matches, c)
			}
		case "root":
			if c.Root {
				matches = append(matches, c)
			}
		default:
			if rev != "" && (strings.HasPrefix(c.ChangeID, rev) || strings.HasPrefix(c.CommitID, rev)) {
				matches = append(matches, c)
			}
		}
	}
	switch len(matches) {
	case 1:
		return &matches[0], nil
	case 0:
		return nil, fmt.Errorf("revision %q doesn't match any commit", rev)
	default:
		return nil, fmt.Errorf("revision %q is ambiguous", rev)
	}
}

func (r *Repo) WorkingCopyEntry() (*vcs.LogEntry, error) {
	c, err := r.find("@")
	if err != nil {
		return nil, err
	}
	entry := c.entry()
	return &entry, nil
}

// CommitID returns rev's full commit ID.
func (r *Repo) CommitID(rev string) (string, error) {
	c, err := r.find(rev)
	if err != nil {
		return "", err
	}
	return c.CommitID, nil
}

// ParentCommit returns the commit ID of rev's only parent.
func (r *Repo) ParentCommit(rev string) (string, error) {
	c, err := r.find(rev)
	if err != nil {
		return "", err
	}
	if len(c.Parents) != 1 {
		return "", fmt.Errorf("revision %q has %d parents", rev, len(c.Parents))
	}
	return c.Parents[0], nil
}

func (r *Repo) Description(rev string) (string, error) {
	c, err := r.find(rev)
	if err != nil {
		return "", err
	}
	return c.Description, nil
}

func (r *Repo) Status() ([]vcs.StatusEntry, error) {
	out, err := r.run("status")
	if err != nil {
		return nil, err
	}
	return ParseChanges(out), nil
}

// Diff returns rev's changes ("" = @) as a git-format unified diff.
func (r *Repo) Diff(rev string) (string, error) {
	args := []string{"diff"}
	if rev != "" {
		args = append(args, "-r", rev)
	}
	out, err := r.run(args...)
	if err != nil {
		return "", err
	}
	return DiffToGit(out), nil
}

func (r *Repo) DiffSummary(rev string) ([]vcs.StatusEntry, error) {
	out, err := r.run("diff", "--summary", "-r", rev)
	if err != nil {
		return nil, err
	}
	return ParseChanges(out), nil
}

// ── Files ───────────────────────────────────────────────────────────────────

func (r *Repo) FileShow(string, string) (string, error) { return "", unsupported("file show") }
func (r *Repo) FileList() ([]string, error)             { return nil, unsupported("file list") }
func (r *Repo) FileAnnotate(string, string) ([]vcs.AnnotateLine, error) {
	return nil, unsupported("annotate")
}
func (r *Repo) FileLog(string, string, int) ([]vcs.LogEntry, error) {
	return nil, unsupported("file history")
}
func (r *Repo) ImageFile(string, string) ([]byte, error) { return nil, unsupported("file show") }
func (r *Repo) ImageParent(rev string) (string, error) {
	parent, err := r.ParentCommit(rev)
	if err != nil {
		return "", fmt.Errorf("merged parent preview unavailable")
	}
	return parent, nil
}

// ── Changes ─────────────────────────────────────────────────────────────────

func (r *Repo) Describe(rev, message string, extra ...string) error {
	return r.exec(append([]string{"describe", rev, "-m", message}, extra...)...)
}

// DescribeCommand runs `butter describe`, which opens $VISUAL or $EDITOR on
// the full description.
func (r *Repo) DescribeCommand(rev string, extra ...string) (*exec.Cmd, error) {
	return r.command(append([]string{"describe", rev}, extra...)...), nil
}

// SquashCommand runs `butter squash`. It never opens an editor; the
// description goes along with the changes.
func (r *Repo) SquashCommand(from, into string) (*exec.Cmd, error) {
	return r.command("squash", "-r", from, "-i", into), nil
}

func (r *Repo) Edit(rev string, extra ...string) error {
	return r.exec(append([]string{"edit", rev}, extra...)...)
}

func (r *Repo) Abandon(rev string, extra ...string) error {
	return r.exec(append([]string{"abandon", rev}, extra...)...)
}

// Absorb ignores extra: butter absorb has no --ignore-immutable, since it
// checks the commits it rewrites itself.
func (r *Repo) Absorb(from string, _ ...string) error {
	args := []string{"absorb"}
	if from != "" {
		args = append(args, "-r", from)
	}
	return r.exec(args...)
}

// Rebase supports srcFlag "-r" or "-s" with placeFlag "--onto"; butter can't
// insert a commit between others.
func (r *Repo) Rebase(srcFlag, src, placeFlag, dest string, extra ...string) error {
	if srcFlag != "-r" && srcFlag != "-s" {
		return unsupported("rebase " + srcFlag)
	}
	if placeFlag != "--onto" {
		return unsupported("rebase " + placeFlag)
	}
	return r.exec(append([]string{"rebase", srcFlag, src, "-d", dest}, extra...)...)
}
func (r *Repo) Revert(string, string, string, ...string) error { return unsupported("revert") }
func (r *Repo) SplitPaths(string, []string, ...string) (string, error) {
	return "", unsupported("split")
}
func (r *Repo) SplitInteractive(string, string, string, []string, ...string) (string, error) {
	return "", unsupported("split")
}

// New starts a commit on top of rev ("" = the working copy) and checks it
// out.
func (r *Repo) New(rev string, _ ...string) error {
	if rev == "" {
		return r.exec("new")
	}
	return r.exec("new", "-r", rev)
}

func (r *Repo) Undo() error { return r.exec("undo") }
func (r *Repo) Redo() error { return r.exec("redo") }

// Conflicts reports none: butter has no merges, so commits can't conflict.
func (r *Repo) Conflicts(string) ([]vcs.ConflictEntry, error) { return nil, nil }
func (r *Repo) FetchConflictSides(string, string) (vcs.ConflictSides, error) {
	return vcs.ConflictSides{}, unsupported("resolve")
}
func (r *Repo) Resolve(string, string, string, ...string) error { return unsupported("resolve") }

// ── Workspaces ──────────────────────────────────────────────────────────────

func (r *Repo) WorkspaceList() ([]vcs.Workspace, error) {
	out, err := r.run("workspace", "list")
	if err != nil {
		return nil, err
	}
	workspaces := ParseWorkspaces(out)
	for i := range workspaces {
		if path, err := r.run("workspace", "path", workspaces[i].Name); err == nil {
			workspaces[i].Root = strings.TrimSpace(path)
		}
	}
	return workspaces, nil
}

// WorkspaceAdd adds a workspace named name, or after destination's last path
// element. butter chooses the workspace's directory itself.
func (r *Repo) WorkspaceAdd(destination, name string, revisions ...string) error {
	if name == "" {
		name = filepath.Base(filepath.Clean(destination))
	}
	if name == "" || name == "." || name == string(filepath.Separator) {
		return errors.New("workspace name is required")
	}
	args := []string{"workspace", "add", name}
	for _, rev := range revisions {
		if rev != "" {
			args = append(args, "-r", rev)
			break
		}
	}
	return r.exec(args...)
}

func (r *Repo) WorkspaceForget(names ...string) error {
	if len(names) == 0 {
		return errors.New("at least one workspace name is required")
	}
	for _, name := range names {
		if err := r.exec("workspace", "forget", name); err != nil {
			return err
		}
	}
	return nil
}

func (r *Repo) WorkspaceRename(string) error { return unsupported("workspace rename") }

// WorkspaceUpdateStale has nothing to do: butter never rewrites another
// workspace's working copy.
func (r *Repo) WorkspaceUpdateStale() error { return nil }

// ── Bookmarks and tags ──────────────────────────────────────────────────────

func (r *Repo) BookmarkList() (string, error) { return r.run("bookmark", "list") }

func (r *Repo) BookmarkSet(name, rev string, _ ...string) error {
	args := []string{"bookmark", "set", name}
	if rev != "" {
		args = append(args, "-r", rev)
	}
	return r.exec(args...)
}

func (r *Repo) BookmarkCreate(name, rev string, _ ...string) error { return r.BookmarkSet(name, rev) }
func (r *Repo) BookmarkMove(name, rev string, _ ...string) error   { return r.BookmarkSet(name, rev) }

func (r *Repo) BookmarkDelete(name string, _ ...string) error {
	return r.exec("bookmark", "delete", name)
}

func (r *Repo) BookmarkRename(string, string) error    { return unsupported("bookmark rename") }
func (r *Repo) BookmarkForget(string, ...string) error { return unsupported("bookmark forget") }
func (r *Repo) BookmarkTrack(string) error             { return unsupported("bookmark track") }
func (r *Repo) BookmarkUntrack(string) error           { return unsupported("bookmark untrack") }
func (r *Repo) TagList() (string, error)               { return "", unsupported("tags") }
func (r *Repo) TagSet(string, string, ...string) error { return unsupported("tags") }
func (r *Repo) TagDelete(string, ...string) error      { return unsupported("tags") }
func (r *Repo) PushTags() error                        { return unsupported("tags") }
func (r *Repo) RemoteRename(string, string) error      { return unsupported("remote rename") }
func (r *Repo) RemoteSetURL(string, string) error      { return unsupported("remote set-url") }

// ── Sync ────────────────────────────────────────────────────────────────────

func (r *Repo) Fetch(...string) error { return r.exec("fetch") }

// Push sends opts.Bookmark, or every local bookmark when it is empty, since
// butter pushes only named bookmarks.
func (r *Repo) Push(opts vcs.PushOptions, _ ...string) error {
	if opts.Tag != "" {
		return unsupported("tags")
	}
	bookmarks := []string{opts.Bookmark}
	if opts.Bookmark == "" {
		listing, err := r.run("bookmark", "list")
		if err != nil {
			return err
		}
		bookmarks = ParseLocalBookmarks(listing)
		if len(bookmarks) == 0 {
			return errors.New("no bookmarks to push")
		}
	}
	args := []string{"push"}
	for _, name := range bookmarks {
		args = append(args, "-b", name)
	}
	if opts.Remote != "" {
		args = append(args, "--remote", opts.Remote)
	}
	return r.exec(args...)
}

func (r *Repo) RemoteList() (string, error)      { return r.run("remote", "list") }
func (r *Repo) RemoteAdd(name, url string) error { return r.exec("remote", "add", name, url) }
func (r *Repo) RemoteRemove(name string) error   { return r.exec("remote", "remove", name) }

// ── Reviews and timelines ───────────────────────────────────────────────────

// ReviewCommand runs `butter review`, which lists the commit's changes and
// signs with the configured security key or system password.
func (r *Repo) ReviewCommand(rev string) *exec.Cmd {
	return r.command("review", rev)
}

func (r *Repo) Timeline(rev string) ([]vcs.TimelineEvent, error) {
	out, err := r.run("timeline", "-r", rev, "--json")
	if err != nil {
		return nil, err
	}
	return ParseTimeline(out)
}

func (r *Repo) RedactCommand(rev string, event int) *exec.Cmd {
	return r.command("redact", "-r", rev, fmt.Sprint(event))
}

func (r *Repo) UnredactCommand(rev string, event int, rule string, which int) *exec.Cmd {
	return r.command("unredact", "-r", rev, "--which", fmt.Sprint(which), fmt.Sprint(event), rule)
}
