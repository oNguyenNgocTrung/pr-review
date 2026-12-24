package review

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	// DiffPartsDir is the directory under ContextDir holding the diff cut
	// into parts (see splitDiff).
	DiffPartsDir = "diff"
	// maxPartBytes and maxPartLines bound one part, so that a single Read
	// call returns all of it: the Read tool refuses a file over 256 KB and
	// returns about 50 KB of a longer one.
	maxPartBytes = 30 << 10
	maxPartLines = 600
	// continuedLine follows the repeated header of a cut file (see splitDiff).
	continuedLine = "(continued)"
)

// DiffPart is one part of the diff: the file <ContextDir>/<File>, the changed
// paths it covers in diff order, and its number of lines.
type DiffPart struct {
	File  string   `json:"file"`
	Paths []string `json:"paths"`
	Lines int      `json:"lines"`
}

// diffChunk is a run of whole lines of one file's diff.
type diffChunk struct {
	path string
	text []byte
}

// splitDiff cuts a unified diff into parts of at most maxBytes and maxLines
// each, which together hold every line of it once. Whole files are kept
// together when they fit. A file's diff that does not fit one part is cut
// between hunks, and a hunk that does not fit is cut between lines; every
// piece after the first starts with the file's header lines again, then a
// line "(continued)". A single line longer than maxBytes is a part of its
// own. The diff of a file whose path is in skip is left out.
func splitDiff(diff []byte, maxBytes, maxLines int, skip map[string]bool) []diffChunkGroup {
	var chunks []diffChunk
	for _, sec := range diffSections(diff) {
		cs := sectionChunks(sec, maxBytes, maxLines)
		if len(cs) > 0 && skip[cs[0].path] {
			continue
		}
		chunks = append(chunks, cs...)
	}
	var groups []diffChunkGroup
	var cur diffChunkGroup
	for _, c := range chunks {
		n := bytes.Count(c.text, []byte("\n"))
		if len(cur.text) > 0 && (len(cur.text)+len(c.text) > maxBytes || cur.lines+n > maxLines) {
			groups = append(groups, cur)
			cur = diffChunkGroup{}
		}
		cur.text = append(cur.text, c.text...)
		cur.lines += n
		if !slices.Contains(cur.paths, c.path) {
			cur.paths = append(cur.paths, c.path)
		}
	}
	if len(cur.text) > 0 {
		groups = append(groups, cur)
	}
	return groups
}

// diffChunkGroup is the content of one part.
type diffChunkGroup struct {
	paths []string
	text  []byte
	lines int
}

// diffSections cuts diff before every line starting "diff --git ". Text
// before the first such line is a section of its own.
func diffSections(diff []byte) [][]byte {
	var out [][]byte
	start := 0
	for i := 0; i < len(diff); {
		end := bytes.IndexByte(diff[i:], '\n')
		if end < 0 {
			end = len(diff)
		} else {
			end += i + 1
		}
		if i > start && bytes.HasPrefix(diff[i:end], []byte("diff --git ")) {
			out = append(out, diff[start:i])
			start = i
		}
		i = end
	}
	if start < len(diff) {
		out = append(out, diff[start:])
	}
	return out
}

// sectionChunks is one file's diff as chunks that each fit a part.
func sectionChunks(sec []byte, maxBytes, maxLines int) []diffChunk {
	lines := bytes.SplitAfter(sec, []byte("\n"))
	if n := len(lines); n > 0 && len(lines[n-1]) == 0 {
		lines = lines[:n-1]
	}
	path := sectionPath(lines)
	if len(sec) <= maxBytes && len(lines) <= maxLines {
		return []diffChunk{{path: path, text: sec}}
	}
	// The header runs to the first hunk.
	h := 0
	for h < len(lines) && !bytes.HasPrefix(lines[h], []byte("@@")) {
		h++
	}
	header := bytes.Join(lines[:h], nil)
	if len(header) > maxBytes/2 || h > maxLines/2 {
		header = nil // not a header worth repeating
		h = 0
	}
	cont := append(slices.Clone(header), []byte(continuedLine+"\n")...)
	var out []diffChunk
	cur, curLines := slices.Clone(header), h
	body := false
	flush := func() {
		if body {
			out = append(out, diffChunk{path: path, text: cur})
		}
		cur, curLines, body = slices.Clone(cont), h+1, false
	}
	for i := h; i < len(lines); {
		// Take a whole hunk when it fits what is left, or an empty part.
		j := i + 1
		for j < len(lines) && !bytes.HasPrefix(lines[j], []byte("@@")) {
			j++
		}
		size := 0
		for _, l := range lines[i:j] {
			size += len(l)
		}
		if len(cur)+size <= maxBytes && curLines+j-i <= maxLines {
			cur = append(cur, bytes.Join(lines[i:j], nil)...)
			curLines += j - i
			body = true
			i = j
			continue
		}
		if body {
			flush()
			continue
		}
		// The hunk alone does not fit: cut it between lines.
		for ; i < j; i++ {
			if body && (len(cur)+len(lines[i]) > maxBytes || curLines+1 > maxLines) {
				flush()
			}
			cur = append(cur, lines[i]...)
			curLines++
			body = true
		}
	}
	if body {
		out = append(out, diffChunk{path: path, text: cur})
	}
	return out
}

// sectionPath is the path a file's diff is about: the new path, or the old
// one of a deleted file.
func sectionPath(lines [][]byte) string {
	var old, first string
	for _, l := range lines {
		s := strings.TrimRight(string(l), "\r\n")
		switch {
		case strings.HasPrefix(s, "@@"):
			if old != "" {
				return old
			}
			return first
		case strings.HasPrefix(s, "+++ b/"):
			return unquotePath(s[len("+++ b/"):])
		case strings.HasPrefix(s, "--- a/"):
			old = unquotePath(s[len("--- a/"):])
		case strings.HasPrefix(s, "rename to "):
			first = unquotePath(s[len("rename to "):])
		case strings.HasPrefix(s, "diff --git ") && first == "":
			if i := strings.LastIndex(s, " b/"); i >= 0 {
				first = unquotePath(s[i+len(" b/"):])
			}
		}
	}
	if old != "" {
		return old
	}
	return first
}

// unquotePath drops the tab git puts after a path with spaces and a trailing
// quote of a quoted path.
func unquotePath(s string) string {
	s, _, _ = strings.Cut(s, "\t")
	return strings.TrimSuffix(s, `"`)
}

// writeDiffParts cuts <ctxDir>/diff.patch into <ctxDir>/diff/<nnn>.patch and
// returns the parts in order, leaving out the files in skip. An empty diff
// has no parts.
func writeDiffParts(ctxDir string, skip map[string]bool) ([]DiffPart, error) {
	diff, err := os.ReadFile(filepath.Join(ctxDir, "diff.patch"))
	if err != nil {
		return nil, fmt.Errorf("review: workspace: %w", err)
	}
	groups := splitDiff(diff, maxPartBytes, maxPartLines, skip)
	parts := make([]DiffPart, 0, len(groups))
	if len(groups) == 0 {
		return parts, nil
	}
	dir := filepath.Join(ctxDir, DiffPartsDir)
	if err := os.Mkdir(dir, 0o755); err != nil {
		return nil, fmt.Errorf("review: workspace: %w", err)
	}
	for i, g := range groups {
		name := fmt.Sprintf("%03d.patch", i+1)
		if err := writeNew(filepath.Join(dir, name), g.text); err != nil {
			return nil, err
		}
		parts = append(parts, DiffPart{File: DiffPartsDir + "/" + name, Paths: g.paths, Lines: g.lines})
	}
	return parts, nil
}

// sourceLine is a line of a source file at the commit under review; the zero
// value is none.
type sourceLine struct {
	path string
	line int
}

// partPositions maps each part of the Workspace ws, line by line, to the
// source lines it shows: out[i][n-1] is what line n of parts[i] is, none for a
// header or a removed line.
func partPositions(ws string, parts []DiffPart) (out [][]sourceLine, err error) {
	var r diffReader
	for _, p := range parts {
		b, err := os.ReadFile(filepath.Join(ws, ContextDir, filepath.FromSlash(p.File)))
		if err != nil {
			return nil, err
		}
		var lines []sourceLine
		repeated := false // inside a header repeated in the middle of a hunk
		for _, line := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
			var at sourceLine
			switch {
			case r.inHunk() && line == continuedLine:
				repeated = false
			case repeated || r.inHunk() && strings.HasPrefix(line, "diff --git "):
				repeated = true
			default:
				if n := r.next(line); n > 0 {
					at = sourceLine{r.path, n}
				}
			}
			lines = append(lines, at)
		}
		out = append(out, lines)
	}
	return out, nil
}

// atPosition returns the line of path that the parts show at patch position n, or
// 0 when no part shows one there or two parts show different ones.
func atPosition(parts [][]sourceLine, path string, n int) int {
	found := 0
	for _, lines := range parts {
		if n < 1 || n > len(lines) || lines[n-1].path != filepath.ToSlash(filepath.Clean(path)) {
			continue
		}
		if found != 0 && found != lines[n-1].line {
			return 0
		}
		found = lines[n-1].line
	}
	return found
}

// partReads follows a call's stream events and remembers which parts of the
// diff a Read call returned in full.
type partReads struct {
	ws      string         // the Workspace, which relative paths are under
	parts   map[string]int // absolute file path -> index into the parts
	lines   []int          // each part's number of lines
	pending map[string]int // tool_use id -> part index
	read    map[int]bool
}

// newPartReads follows the parts of the Workspace ws.
func newPartReads(ws string, parts []DiffPart) *partReads {
	p := &partReads{ws: ws, parts: map[string]int{}, pending: map[string]int{}, read: map[int]bool{}}
	for i, d := range parts {
		p.parts[filepath.Join(ws, ContextDir, filepath.FromSlash(d.File))] = i
		p.lines = append(p.lines, d.Lines)
	}
	return p
}

// observe takes one stream event. A part counts as read once a Read call
// that asked for all of it (no offset past the first line, no limit under
// its length) came back without an error.
func (p *partReads) observe(line json.RawMessage) {
	var ev struct {
		Type    string `json:"type"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &ev) != nil || (ev.Type != "assistant" && ev.Type != "user") {
		return
	}
	var content []struct {
		Type      string `json:"type"`
		ID        string `json:"id"`
		Name      string `json:"name"`
		ToolUseID string `json:"tool_use_id"`
		IsError   bool   `json:"is_error"`
		Input     struct {
			FilePath string  `json:"file_path"`
			Offset   float64 `json:"offset"`
			Limit    float64 `json:"limit"`
		} `json:"input"`
	}
	if json.Unmarshal(ev.Message.Content, &content) != nil {
		return // a plain string: no tool call in it
	}
	for _, c := range content {
		switch {
		case ev.Type == "assistant" && c.Type == "tool_use" && c.Name == "Read" && c.ID != "":
			path := c.Input.FilePath
			if !filepath.IsAbs(path) {
				path = filepath.Join(p.ws, path) // the call's working directory
			}
			i, ok := p.parts[filepath.Clean(path)]
			if ok && c.Input.Offset <= 1 && (c.Input.Limit == 0 || int(c.Input.Limit) >= p.lines[i]) {
				p.pending[c.ID] = i
			}
		case ev.Type == "user" && c.Type == "tool_result":
			if i, ok := p.pending[c.ToolUseID]; ok {
				delete(p.pending, c.ToolUseID)
				if !c.IsError {
					p.read[i] = true
				}
			}
		}
	}
}

// unread lists the indexes of the parts not read, in order.
func (p *partReads) unread() []int {
	var out []int
	for i := range p.lines {
		if !p.read[i] {
			out = append(out, i)
		}
	}
	return out
}
