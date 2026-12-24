package review

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// builtin holds the prompts compiled into the binary, under prompts/.
//
//go:embed prompts/SKILL.md prompts/verify.md prompts/recheck.md prompts/lessons.md
var builtin embed.FS

// promptSet is what a Round tells Claude: the system prompts of its three
// kinds of call, and the settings in the frontmatter of SKILL.md.
type promptSet struct {
	hunt, verify, recheck string
	allowedTools          []string       // of every call
	huntTimeout           time.Duration  // 0: not set
	huntBudgetUSD         float64        // 0: no limit
	huntSchema            map[string]any // of the hunt call's answer
}

// defaultTools are the tools of a SKILL.md that does not declare
// allowed-tools: read-only, and none that reaches the network.
var defaultTools = []string{"Read", "Grep", "Glob"}

// loadPrompts reads the prompts from dir, or the built-in ones when dir is
// "". The hunt call's is the SKILL.md body, then "\n\n" and lessons.md when
// that file exists and is not blank. The verify call's is verify.md and the
// recheck call's recheck.md; each must exist and not be blank.
func loadPrompts(dir string) (promptSet, error) {
	var ps promptSet
	fail := func(err error) (promptSet, error) {
		return promptSet{}, fmt.Errorf("review: replay: prompts: %w", err)
	}
	raw, err := readPrompt(dir, "SKILL.md")
	if err != nil {
		return fail(err)
	}
	head, body, err := splitFrontmatter(raw)
	if err == nil {
		err = ps.setFrontmatter(head)
	}
	if err != nil {
		return fail(fmt.Errorf("%s: %w", filepath.Join(dir, "SKILL.md"), err))
	}
	ps.hunt = body
	lessons, err := readPrompt(dir, "lessons.md")
	switch {
	case err == nil && strings.TrimSpace(lessons) != "":
		ps.hunt += "\n\n" + lessons
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return fail(err)
	}
	for name, dst := range map[string]*string{"verify.md": &ps.verify, "recheck.md": &ps.recheck} {
		if *dst, err = readPrompt(dir, name); err != nil {
			return fail(err)
		}
		if strings.TrimSpace(*dst) == "" {
			return fail(fmt.Errorf("%s is empty", filepath.Join(dir, name)))
		}
	}
	return ps, nil
}

// readPrompt reads the file name of dir, or the built-in one when dir is "".
func readPrompt(dir, name string) (string, error) {
	var b []byte
	var err error
	if dir == "" {
		b, err = builtin.ReadFile("prompts/" + name)
	} else {
		b, err = os.ReadFile(filepath.Join(dir, name))
	}
	return string(b), err
}

// splitFrontmatter cuts a SKILL.md into its YAML frontmatter and the body
// after it, without leading blank lines. An empty body is an error.
func splitFrontmatter(raw string) (head, body string, err error) {
	lines := strings.SplitAfter(strings.TrimPrefix(raw, "\ufeff"), "\n")
	isFence := func(l string) bool { return strings.TrimRight(l, "\r\n") == "---" }
	if !isFence(lines[0]) {
		return "", "", errors.New("no frontmatter")
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if isFence(lines[i]) {
			end = i
			break
		}
	}
	if end < 0 {
		return "", "", errors.New("unterminated frontmatter")
	}
	rest := lines[end+1:]
	for len(rest) > 0 && strings.TrimSpace(rest[0]) == "" {
		rest = rest[1:]
	}
	body = strings.Join(rest, "")
	if strings.TrimSpace(body) == "" {
		return "", "", errors.New("empty body")
	}
	return strings.Join(lines[1:end], ""), body, nil
}

// setFrontmatter fills the settings of ps from the YAML head.
func (ps *promptSet) setFrontmatter(head string) error {
	var fm struct {
		AllowedTools any            `yaml:"allowed-tools"` // a list, or one comma-separated string
		Timeout      string         `yaml:"timeout"`
		MaxBudget    float64        `yaml:"max-budget"`
		OutputSchema map[string]any `yaml:"output-schema"`
	}
	if err := yaml.Unmarshal([]byte(head), &fm); err != nil {
		return err
	}
	ps.huntBudgetUSD, ps.huntSchema = fm.MaxBudget, fm.OutputSchema
	if fm.Timeout != "" {
		d, err := time.ParseDuration(fm.Timeout)
		if err != nil {
			return fmt.Errorf("timeout: %w", err)
		}
		ps.huntTimeout = d
	}
	var names []string
	switch v := fm.AllowedTools.(type) {
	case string:
		names = strings.Split(v, ",")
	case []any:
		for _, x := range v {
			names = append(names, fmt.Sprint(x))
		}
	}
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" {
			ps.allowedTools = append(ps.allowedTools, n)
		}
	}
	if len(ps.allowedTools) == 0 {
		ps.allowedTools = defaultTools
	}
	return nil
}
