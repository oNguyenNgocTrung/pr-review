package review

import (
	"regexp"
	"strconv"
	"strings"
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
	var (
		path             string // current file's new path; "" for /dev/null or none
		oldLeft, newLeft int    // lines still expected in the current hunk
		newLn            int    // next new-side line number
	)
	for _, line := range strings.Split(string(unified), "\n") {
		if oldLeft > 0 || newLeft > 0 {
			// Inside a hunk the counts decide what a line is, so content that
			// looks like a header ("--- x", "+++ y") is not mistaken for one.
			consumed := true
			switch {
			case strings.HasPrefix(line, "\\"):
				// "\ No newline at end of file" belongs to no side.
			case strings.HasPrefix(line, "-"):
				oldLeft--
			case strings.HasPrefix(line, "+"):
				newLeft--
				mark(anchors, path, newLn)
				newLn++
			case strings.HasPrefix(line, " "):
				oldLeft--
				newLeft--
				mark(anchors, path, newLn)
				newLn++
			default:
				oldLeft, newLeft = 0, 0 // truncated hunk; reinterpret the line
				consumed = false
			}
			if consumed {
				continue
			}
		}
		switch {
		case strings.HasPrefix(line, "diff --git "):
			path = ""
		case strings.HasPrefix(line, "+++ "):
			path = newPath(line[len("+++ "):])
			if path != "" {
				if _, ok := anchors[path]; !ok {
					anchors[path] = map[int]bool{}
				}
			}
		case strings.HasPrefix(line, "@@ "):
			m := hunkHeader.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			oldLeft = count(m[1])
			newLn, _ = strconv.Atoi(m[2])
			newLeft = count(m[3])
		}
	}
	return anchors
}

// count parses an optional hunk length; a missing one means 1.
func count(s string) int {
	if s == "" {
		return 1
	}
	n, _ := strconv.Atoi(s)
	return n
}

func mark(a Anchors, path string, line int) {
	if path != "" {
		a[path][line] = true
	}
}

// newPath extracts the path from the text after "+++ ": "b/<path>", possibly
// git-quoted, or /dev/null (returns "").
func newPath(s string) string {
	if i := strings.IndexByte(s, '\t'); i >= 0 {
		s = s[:i]
	}
	if strings.HasPrefix(s, `"`) {
		if u, err := strconv.Unquote(s); err == nil {
			s = u
		}
	}
	if s == "/dev/null" || !strings.HasPrefix(s, "b/") {
		return ""
	}
	return s[len("b/"):]
}
