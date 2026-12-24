package claude_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/oNguyenNgocTrung/pr-review/claude"
)

func TestArgsRestrictedFlag(t *testing.T) {
	r := claude.Runner{Bin: "claude"}
	sp := claude.Spec{Prompt: "x"}

	args, err := r.Args(sp)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(args, "--restricted") {
		t.Errorf("--restricted present without Spec.Restricted: %v", args)
	}

	sp.Restricted = true
	args, err = r.Args(sp)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(args, "--restricted") {
		t.Errorf("--restricted missing: %v", args)
	}
}

// Each flag Args passes is either one MissingFlags looks for, or known here not
// to need it. A new flag fails this test until it is in one of the two lists.
func TestRequiredFlagsFollowArgs(t *testing.T) {
	sp := claude.Spec{Prompt: "x", AllowedTools: []string{"Read"}, OutputSchema: map[string]any{"type": "object"},
		Workspace: "w", Timeout: 1, MaxBudgetUSD: 1, MaxTurns: 1, Model: "m", Restricted: true,
		AppendSystemPrompt: "s", StopIfUsageHigh: true}
	v := reflect.ValueOf(sp)
	for i := range v.NumField() {
		if v.Field(i).IsZero() {
			t.Fatalf("set Spec.%s here: it may add a flag", v.Type().Field(i).Name)
		}
	}
	args, err := claude.Runner{Bin: "claude"}.Args(sp)
	if err != nil {
		t.Fatal(err)
	}
	var passed []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			passed = append(passed, a)
		}
	}
	known := append([]string{
		// Older than --restricted: a Claude Code that has it has these.
		"-p", "--output-format", "--verbose", "--setting-sources", "--strict-mcp-config", "--allowedTools",
		"--permission-mode", "--max-budget-usd", "--model", "--append-system-prompt",
		// The same, and --help does not list it.
		"--max-turns",
	}, claude.RequiredFlags...)
	slices.Sort(passed)
	slices.Sort(known)
	if !slices.Equal(passed, known) {
		t.Errorf("Args passes  %q\nRequiredFlags and the list here hold %q", passed, known)
	}
}

func TestArgsAppendSystemPrompt(t *testing.T) {
	r := claude.Runner{Bin: "claude"}
	sp := claude.Spec{Prompt: "  o/r#7@abc  ", Restricted: true, Model: "m"}

	plain, err := r.Args(sp)
	if err != nil {
		t.Fatal(err)
	}
	if got := argAfter(plain, "-p"); got != "o/r#7@abc" {
		t.Errorf("-p = %q, want the trimmed prompt", got)
	}
	if slices.Contains(plain, "--append-system-prompt") {
		t.Errorf("--append-system-prompt present without AppendSystemPrompt: %v", plain)
	}

	sp.AppendSystemPrompt = "You are the Reviewer."
	got, err := r.Args(sp)
	if err != nil {
		t.Fatal(err)
	}
	if p := argAfter(got, "-p"); p != "o/r#7@abc" {
		t.Errorf("-p = %q, want the prompt alone", p)
	}
	if s := argAfter(got, "--append-system-prompt"); s != "You are the Reviewer." {
		t.Errorf("--append-system-prompt = %q", s)
	}
	// Apart from the appended flag, nothing changes.
	rest := slices.Clone(got)
	if i := slices.Index(rest, "--append-system-prompt"); i >= 0 {
		rest = slices.Delete(rest, i, i+2)
	}
	if !slices.Equal(rest, plain) {
		t.Errorf("other args changed:\n got %q\nwant %q", rest, plain)
	}
}

func argAfter(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func TestBaseTools(t *testing.T) {
	if got := claude.BaseTools([]string{"Bash(git:*)", "Read", "Bash(ls)"}); !slices.Equal(got, []string{"Bash", "Read"}) {
		t.Errorf("base tools = %v", got)
	}
}
