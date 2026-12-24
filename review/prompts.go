package review

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// builtin holds the prompts compiled into the binary, under prompts/.
//
//go:embed prompts/SKILL.md prompts/verify.md prompts/recheck.md prompts/lessons.md
var builtin embed.FS

// promptSet holds the system prompts of a Round's three kinds of call.
type promptSet struct{ hunt, verify, recheck string }

// CheckPrompts fails when Replay with dir as its PromptsDir would refuse to
// start a Round.
func CheckPrompts(dir string) error {
	_, err := loadPrompts(dir)
	return err
}

// loadPrompts reads the prompts from dir, or the built-in ones when dir is
// "". The hunt call's is SKILL.md, then "\n\n" and lessons.md when that file
// exists and is not blank. The verify call's is verify.md and the recheck
// call's recheck.md. All but lessons.md must exist and not be blank.
func loadPrompts(dir string) (promptSet, error) {
	var ps promptSet
	for name, dst := range map[string]*string{"SKILL.md": &ps.hunt, "verify.md": &ps.verify, "recheck.md": &ps.recheck} {
		var err error
		if *dst, err = readPrompt(dir, name); err == nil && strings.TrimSpace(*dst) == "" {
			err = fmt.Errorf("%s is empty", filepath.Join(dir, name))
		}
		if err != nil {
			return promptSet{}, fmt.Errorf("review: replay: prompts: %w", err)
		}
	}
	lessons, err := readPrompt(dir, "lessons.md")
	switch {
	case err == nil && strings.TrimSpace(lessons) != "":
		ps.hunt += "\n\n" + lessons
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return promptSet{}, fmt.Errorf("review: replay: prompts: %w", err)
	}
	return ps, nil
}

// readPrompt reads the text of the file name of dir, or of the built-in one
// when dir is "" (see skipFrontmatter).
func readPrompt(dir, name string) (string, error) {
	var b []byte
	var err error
	if dir == "" {
		b, err = builtin.ReadFile("prompts/" + name)
	} else {
		b, err = os.ReadFile(filepath.Join(dir, name))
	}
	if err != nil {
		return "", err
	}
	text, err := skipFrontmatter(string(b))
	if err != nil {
		return "", fmt.Errorf("%s: %w", filepath.Join(dir, name), err)
	}
	return text, nil
}

// skipFrontmatter returns raw without the frontmatter it may start with (a
// line "---" up to the next one) and the blank lines after it. Nothing in the
// frontmatter is used: a prompt file may be shared with a tool that reads it.
func skipFrontmatter(raw string) (string, error) {
	lines := strings.SplitAfter(strings.TrimPrefix(raw, "\ufeff"), "\n")
	isFence := func(l string) bool { return strings.TrimRight(l, "\r\n") == "---" }
	if !isFence(lines[0]) {
		return raw, nil
	}
	end := slices.IndexFunc(lines[1:], isFence)
	if end < 0 {
		return "", errors.New("unterminated frontmatter")
	}
	rest := lines[end+2:]
	for len(rest) > 0 && strings.TrimSpace(rest[0]) == "" {
		rest = rest[1:]
	}
	return strings.Join(rest, ""), nil
}
