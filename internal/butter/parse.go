package butter

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"gojo/internal/vcs"
)

// shortIDLen is how many characters of an ID the log shows, as jj does.
const shortIDLen = 8

// Commit is one entry of `butter log --json`.
type Commit struct {
	ChangeID        string   `json:"change_id"`
	CommitID        string   `json:"commit_id"`
	Parents         []string `json:"parents"`
	Author          Person   `json:"author"`
	Date            string   `json:"date"`
	Description     string   `json:"description"`
	Empty           bool     `json:"empty"`
	Bookmarks       []string `json:"bookmarks"`
	RemoteBookmarks []string `json:"remote_bookmarks"`
	WorkingCopy     bool     `json:"working_copy"`
	Workspaces      []string `json:"workspaces"`
	Published       bool     `json:"published"`
	Trunk           bool     `json:"trunk"`
	Root            bool     `json:"root"`
	Reviews         []struct {
		Reviewer string `json:"reviewer"`
	} `json:"reviews"`
	Graph struct {
		Node  string   `json:"node"`
		Body  string   `json:"body"`
		Edges []string `json:"edges"`
	} `json:"graph"`
}

// Person is a commit's author.
type Person struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

// ParseLog parses `butter log --json` output.
func ParseLog(raw string) ([]Commit, error) {
	var commits []Commit
	if err := json.Unmarshal([]byte(raw), &commits); err != nil {
		return nil, fmt.Errorf("parse butter log: %w", err)
	}
	return commits, nil
}

// LogEntries converts commits to log entries, with the shortest unique ID
// prefixes among them.
func LogEntries(commits []Commit) []vcs.LogEntry {
	entries := make([]vcs.LogEntry, len(commits))
	for i, c := range commits {
		entries[i] = c.entry()
	}
	setUniquePrefixLens(entries)
	return entries
}

func (c Commit) entry() vcs.LogEntry {
	subject, _, _ := strings.Cut(c.Description, "\n")
	var reviewers []string
	for _, review := range c.Reviews {
		if !slices.Contains(reviewers, review.Reviewer) {
			reviewers = append(reviewers, review.Reviewer)
		}
	}
	return vcs.LogEntry{
		ChangeID:      short(c.ChangeID),
		CommitID:      short(c.CommitID),
		Authors:       c.Author.Email,
		Date:          c.Date,
		Subject:       strings.TrimSpace(subject),
		Bookmarks:     append(slices.Clone(c.Bookmarks), c.RemoteBookmarks...),
		Workspaces:    c.Workspaces,
		IsWorkingCopy: c.WorkingCopy,
		IsImmutable:   c.Published,
		Reviewers:     reviewers,
		HeaderPrefix:  c.Graph.Node,
		BodyPrefix:    c.Graph.Body,
		EdgeLines:     c.Graph.Edges,
	}
}

func short(id string) string {
	if len(id) > shortIDLen {
		return id[:shortIDLen]
	}
	return id
}

// timelineEvent is one entry of `butter timeline --json`.
type timelineEvent struct {
	TimeMillis      int64 `json:"time_millis"`
	TZOffsetMinutes int   `json:"tz_offset_minutes"`
	Actor           struct {
		Type    string `json:"type"`
		Name    string `json:"name"`
		Email   string `json:"email"`
		Model   string `json:"model"`
		Harness string `json:"harness"`
	} `json:"actor"`
	Kind  string `json:"kind"`
	Text  string `json:"text"`
	Tool  string `json:"tool"`
	Input string `json:"input"`
	Files []struct {
		Path   string `json:"path"`
		Status string `json:"status"`
	} `json:"files"`
	Redacted  []string `json:"redacted"`
	RemovedBy string   `json:"removed_by"`
}

// ParseTimeline parses `butter timeline --json` output. An event's position
// is its number, which redact and unredact take.
func ParseTimeline(raw string) ([]vcs.TimelineEvent, error) {
	var recorded []timelineEvent
	if err := json.Unmarshal([]byte(raw), &recorded); err != nil {
		return nil, fmt.Errorf("parse butter timeline: %w", err)
	}
	events := make([]vcs.TimelineEvent, len(recorded))
	for i, e := range recorded {
		when := time.UnixMilli(e.TimeMillis).In(time.FixedZone("", e.TZOffsetMinutes*60))
		actor := e.Actor.Name
		if e.Actor.Type == "agent" && e.Actor.Model != "" {
			actor += " (" + e.Actor.Model + ")"
		}
		event := vcs.TimelineEvent{
			Index:     i,
			Date:      when.Format("2006-01-02 15:04"),
			Actor:     actor,
			Kind:      e.Kind,
			Text:      e.Text,
			Tool:      e.Tool,
			Redacted:  e.Redacted,
			RemovedBy: e.RemovedBy,
		}
		if e.Kind == "tool" {
			event.Text = e.Input
		}
		for _, f := range e.Files {
			status := vcs.StatusModified
			switch f.Status {
			case "added":
				status = vcs.StatusAdded
			case "deleted":
				status = vcs.StatusRemoved
			}
			event.Files = append(event.Files, vcs.TimelineFile{Path: f.Path, Status: status})
		}
		events[i] = event
	}
	return events, nil
}

// setUniquePrefixLens sets each entry's shortest unique change and commit ID
// prefix lengths among the listed entries; butter log doesn't print them.
func setUniquePrefixLens(entries []vcs.LogEntry) {
	changeIDs := make([]string, len(entries))
	commitIDs := make([]string, len(entries))
	for i, e := range entries {
		changeIDs[i] = e.ChangeID
		commitIDs[i] = e.CommitID
	}
	for i := range entries {
		entries[i].ChangeIDPrefixLen = uniquePrefixLen(changeIDs, i)
		entries[i].CommitIDPrefixLen = uniquePrefixLen(commitIDs, i)
	}
}

func uniquePrefixLen(ids []string, i int) int {
	id := ids[i]
	n := 1
	for j, other := range ids {
		if j == i || other == id {
			continue
		}
		common := 0
		for common < len(other) && common < len(id) && other[common] == id[common] {
			common++
		}
		n = max(n, common+1)
	}
	return min(n, len(id))
}

// ParseChanges parses the "M path" lines of `butter status` and
// `butter diff --summary`, skipping the status headings.
func ParseChanges(raw string) []vcs.StatusEntry {
	var entries []vcs.StatusEntry
	for _, line := range strings.Split(raw, "\n") {
		if len(line) < 3 || line[1] != ' ' {
			continue
		}
		path := line[2:]
		switch line[0] {
		case 'A':
			entries = append(entries, vcs.StatusEntry{Path: path, Status: vcs.StatusAdded})
		case 'M':
			entries = append(entries, vcs.StatusEntry{Path: path, Status: vcs.StatusModified})
		case 'D':
			entries = append(entries, vcs.StatusEntry{Path: path, Status: vcs.StatusRemoved})
		}
	}
	return entries
}

// workspaceRe matches a `butter workspace list` line:
//
//	@ default: wzuysvnr 2145ba4b second
var workspaceRe = regexp.MustCompile(`^[@ ] (.+?): ([k-z]+) ([0-9a-f]+)`)

// ParseWorkspaces parses `butter workspace list` output. Roots are left
// empty; `butter workspace path` resolves them.
func ParseWorkspaces(raw string) []vcs.Workspace {
	var workspaces []vcs.Workspace
	for _, line := range strings.Split(raw, "\n") {
		if m := workspaceRe.FindStringSubmatch(line); m != nil {
			workspaces = append(workspaces, vcs.Workspace{Name: m[1], ChangeID: m[2], CommitID: m[3]})
		}
	}
	return workspaces
}

// ParseLocalBookmarks returns the local bookmark names from
// `butter bookmark list`, skipping remote ones ("main@origin: …").
func ParseLocalBookmarks(raw string) []string {
	var names []string
	for _, line := range strings.Split(raw, "\n") {
		name, _, ok := strings.Cut(line, ": ")
		if ok && name != "" && !strings.Contains(name, "@") {
			names = append(names, name)
		}
	}
	return names
}

// DiffToGit rewrites butter's per-file diff headers into git's, so gojo's
// unified-diff parser reads both backends. Content lines always start with
// ' ', '+', '-' or '\', so none of these prefixes can appear inside a hunk.
func DiffToGit(raw string) string {
	lines := strings.Split(raw, "\n")
	for i, line := range lines {
		switch {
		case strings.HasPrefix(line, "diff "):
			path := line[len("diff "):]
			lines[i] = "diff --git a/" + path + " b/" + path
		case strings.HasPrefix(line, "new "):
			lines[i] = "new file mode " + fileMode(line[len("new "):])
		case strings.HasPrefix(line, "deleted "):
			lines[i] = "deleted file mode " + fileMode(line[len("deleted "):])
		case strings.HasPrefix(line, "changed from "):
			from, to, _ := strings.Cut(line[len("changed from "):], " to ")
			lines[i] = "old mode " + fileMode(from) + "\nnew mode " + fileMode(to)
		case strings.HasPrefix(line, "Binary file ") && strings.HasSuffix(line, " differs"):
			path := strings.TrimSuffix(line[len("Binary file "):], " differs")
			lines[i] = "Binary files a/" + path + " and b/" + path + " differ"
		}
	}
	return strings.Join(lines, "\n")
}

func fileMode(kind string) string {
	switch kind {
	case "executable file":
		return "100755"
	case "symlink":
		return "120000"
	case "directory":
		return "040000"
	default:
		return "100644"
	}
}
