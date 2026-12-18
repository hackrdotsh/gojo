package butter

import (
	"regexp"
	"strings"

	"gojo/internal/vcs"
)

// logHeaderRe matches a `butter log` header line:
//
//	@  wzuysvnr 2145ba4b Name <email> 2026-12-17 20:44 main main@origin
//	◆  zzzzzzzz 00000000 root
var logHeaderRe = regexp.MustCompile(`^(\S+)\s+([k-z]+) ([0-9a-f]+)(?: root| (.*?) (\d{4}-\d\d-\d\d \d\d:\d\d|\(invalid time\))((?: \S+)*))$`)

// emailRe extracts the email from butter's "Name <email>" author.
var emailRe = regexp.MustCompile(`<([^>]*)>$`)

// ParseLog parses `butter log` output: a header line per commit followed by
// a "│  " line holding the description's first line. butter draws no graph,
// so every commit sits in one column.
func ParseLog(raw string) []vcs.LogEntry {
	var entries []vcs.LogEntry
	haveBody := false
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimRight(line, "\r")
		if m := logHeaderRe.FindStringSubmatch(line); m != nil {
			symbol := m[1]
			entry := vcs.LogEntry{
				ChangeID:      m[2],
				CommitID:      m[3],
				Date:          m[5],
				IsWorkingCopy: symbol == "@",
				IsImmutable:   symbol == "◆",
				HeaderPrefix:  symbol + "  ",
				BodyPrefix:    "│  ",
			}
			if m[6] != "" {
				entry.Bookmarks = strings.Fields(m[6])
			}
			if email := emailRe.FindStringSubmatch(m[4]); email != nil {
				entry.Authors = email[1]
			} else if m[4] != "(no author)" && m[4] != "" {
				entry.Authors = m[4]
			}
			entries = append(entries, entry)
			haveBody = false
			continue
		}
		body, ok := strings.CutPrefix(line, "│")
		if !ok || haveBody || len(entries) == 0 {
			continue
		}
		haveBody = true
		subject := strings.TrimPrefix(strings.TrimLeft(body, " "), "(empty) ")
		if subject != "(no description)" {
			entries[len(entries)-1].Subject = subject
		}
	}
	setUniquePrefixLens(entries)
	return entries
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
