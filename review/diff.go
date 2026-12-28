package review

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Anchors maps a file's new path to the new-side line numbers of a unified
// diff that a review comment can be attached to: added lines and context
// lines inside a hunk.
type Anchors map[string]map[int]bool

// Has reports whether line of path (new side) is anchorable.
func (a Anchors) Has(path string, line int) bool {
	return a[path][line]
}

var hunkHeader = regexp.MustCompile(`^@@ -\d+(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// ParseDiff reads a unified diff (as printed by `git diff -M`) and returns its
// anchorable lines. Input that is not a diff yields an empty result.
func ParseDiff(unified []byte) Anchors {
	anchors := Anchors{}
	var r diffReader
	for _, line := range strings.Split(string(unified), "\n") {
		n := r.next(line)
		if r.path != "" && anchors[r.path] == nil {
			anchors[r.path] = map[int]bool{}
		}
		if n > 0 {
			anchors[r.path][n] = true
		}
	}
	return anchors
}

// diffReader follows a unified diff line by line.
type diffReader struct {
	path             string // current file's new path; "" for /dev/null or none
	oldLeft, newLeft int    // lines still expected in the current hunk
	newLn            int    // next new-side line number
}

func (r *diffReader) inHunk() bool { return r.oldLeft > 0 || r.newLeft > 0 }

// next reads one line of the diff. It returns the line's number in the file
// r.path when it is an added or a context line, else 0.
func (r *diffReader) next(line string) int {
	if r.inHunk() {
		// Inside a hunk the counts decide what a line is, so content that
		// looks like a header ("--- x", "+++ y") is not mistaken for one.
		switch {
		case strings.HasPrefix(line, "\\"):
			return 0 // "\ No newline at end of file" belongs to no side.
		case strings.HasPrefix(line, "-"):
			r.oldLeft--
			return 0
		case strings.HasPrefix(line, "+"), strings.HasPrefix(line, " "):
			if line[0] == ' ' {
				r.oldLeft--
			}
			r.newLeft--
			r.newLn++
			if r.path == "" {
				return 0
			}
			return r.newLn - 1
		}
		r.oldLeft, r.newLeft = 0, 0 // truncated hunk; reinterpret the line
	}
	switch {
	case strings.HasPrefix(line, "diff --git "):
		r.path = ""
	case strings.HasPrefix(line, "+++ "):
		r.path = newPath(line[len("+++ "):])
	case strings.HasPrefix(line, "@@ "):
		if m := hunkHeader.FindStringSubmatch(line); m != nil {
			r.oldLeft = count(m[1])
			r.newLn, _ = strconv.Atoi(m[2])
			r.newLeft = count(m[3])
		}
	}
	return 0
}

// count parses an optional hunk length; a missing one means 1.
func count(s string) int {
	if s == "" {
		return 1
	}
	n, _ := strconv.Atoi(s)
	return n
}

// newPath extracts the path from a name of the new side of a diff: "b/<path>",
// possibly git-quoted, or /dev/null (returns "").
func newPath(s string) string {
	path, ok := strings.CutPrefix(diffName(s), "b/")
	if !ok {
		return ""
	}
	return path
}

// diffName reads a name as git writes it in a diff: in quotes when it holds a
// quote, a backslash or a control character, and with a tab after it when it holds
// a space.
func diffName(s string) string {
	s, _, _ = strings.Cut(s, "\t")
	if !strings.HasPrefix(s, `"`) {
		return s
	}
	var ascii strings.Builder // Unquote would replace the bytes that are not UTF-8
	for _, c := range []byte(s) {
		if c < utf8.RuneSelf {
			ascii.WriteByte(c)
		} else {
			fmt.Fprintf(&ascii, `\%o`, c)
		}
	}
	if u, err := strconv.Unquote(ascii.String()); err == nil {
		return u
	}
	return s
}
