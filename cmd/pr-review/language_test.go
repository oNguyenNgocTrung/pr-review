package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oNguyenNgocTrung/pr-review/internal/testutil"
	"github.com/oNguyenNgocTrung/pr-review/review"
)

const pr7URL = "https://github.com/acme/app/pull/7"

func TestRunRefusesABadLanguage(t *testing.T) {
	clearEnv(t)
	noGitHub(t)
	t.Setenv("GH_TOKEN", "tok")
	called := filepath.Join(t.TempDir(), "called")
	t.Setenv("CLAUDE_BIN", script(t, "claude", "touch '"+called+"'"))
	for _, c := range []struct {
		variable string
		args     []string
		msg      string
	}{
		{"", []string{"-lang", "vi; rm"}, "error: -lang: language"},
		{"", []string{"-lang", ""}, "error: -lang: language"},
		{"vi", []string{"-post", "-lang", "v1"}, "error: -lang: language"},
		{"v1", nil, "error: PR_REVIEW_LANG: language"},
		{"v1", []string{"-post"}, "error: PR_REVIEW_LANG: language"},
		{"v1", []string{"-lang", "vi"}, "error: PR_REVIEW_LANG: language"},
	} {
		t.Setenv("PR_REVIEW_LANG", c.variable)
		for _, args := range [][]string{append([]string{"run", pr7URL}, c.args...), append(append([]string{"run"}, c.args...), pr7URL)} {
			if code, out := command(args...); code != 1 || !strings.HasPrefix(out, c.msg) {
				t.Errorf("PR_REVIEW_LANG=%q, %q: code %d, want 1 and %q:\n%s", c.variable, args, code, c.msg, out)
			}
		}
	}
	if _, err := os.Stat(called); err == nil {
		t.Error("claude was called")
	}
}

// The setting reaches the Round, and run prints the language and its source.
func TestRunLanguage(t *testing.T) {
	for name, c := range map[string]struct {
		variable      string
		args          []string
		setting, line string
	}{
		"flag after the URL":  {"", []string{pr7URL, "-lang", "vi"}, "vi", "vi (from -lang)"},
		"flag before the URL": {"", []string{"-lang", "vi", pr7URL}, "vi", "vi (from -lang)"},
		"flag over variable":  {"fr", []string{pr7URL, "-lang", "vi"}, "vi", "vi (from -lang)"},
		"blank variable":      {" ", []string{pr7URL}, "auto", "Vietnamese (auto: from the pull request)"},
		"variable":            {"Japanese", []string{pr7URL}, "Japanese", "Japanese (from PR_REVIEW_LANG)"},
		"no setting":          {"", []string{pr7URL}, "auto", "Vietnamese (auto: from the pull request)"},
	} {
		t.Run(name, func(t *testing.T) {
			reviewable(t)
			t.Setenv("GH_TOKEN", "tok")
			t.Setenv("PR_REVIEW_LANG", c.variable)
			code, out := command(append([]string{"run"}, c.args...)...)
			if code != 0 || strings.Count(out, "language  ") != 1 || !strings.Contains(out, "\nlanguage  "+c.line+"\n") {
				t.Errorf("code %d, want one line for %q:\n%s", code, c.line, out)
			}
			got, _ := filepath.Glob(filepath.Join(os.Getenv("HOME"), ".pr-review", "out", "*.context", "pr.json"))
			if len(got) != 1 {
				t.Fatalf("pr.json = %q, want one", got)
			}
			b, err := os.ReadFile(got[0])
			if err != nil {
				t.Fatal(err)
			}
			var doc struct {
				ReviewLanguage string `json:"review_language"`
			}
			if err := json.Unmarshal(b, &doc); err != nil || doc.ReviewLanguage != c.setting {
				t.Errorf("review_language = %q, %v; want %q", doc.ReviewLanguage, err, c.setting)
			}
		})
	}
}

// -post posts the saved Review only when it was made with the setting of now.
func TestPostTheSavedLanguageOnly(t *testing.T) {
	for name, c := range map[string]struct {
		variable    string // of the second run
		first, then []string
		calls       int // to claude, over both runs
		line        string
	}{
		"other flag":       {"", nil, []string{"-lang", "vi"}, 2, "vi (from -lang)"},
		"other variable":   {"vi", nil, nil, 2, "vi (from PR_REVIEW_LANG)"},
		"same flag":        {"", []string{"-lang", "vi"}, []string{"-lang", "vi"}, 1, "vi (from -lang)"},
		"same by variable": {"vi", []string{"-lang", "vi"}, nil, 1, "vi (from PR_REVIEW_LANG)"},
		"auto by flag":     {"", nil, []string{"-lang", "auto"}, 1, "Vietnamese (auto, set by -lang: from the pull request)"},
		"no setting":       {"", nil, nil, 1, "Vietnamese (auto: from the pull request)"},
	} {
		t.Run(name, func(t *testing.T) {
			f := reviewable(t)
			t.Setenv("GH_TOKEN", "tok")
			if code, out := command(append([]string{"run", pr7URL}, c.first...)...); code != 0 {
				t.Fatalf("first run: code %d:\n%s", code, out)
			}
			f.mayPost = true
			t.Setenv("PR_REVIEW_LANG", c.variable)
			code, out := command(append([]string{"run", pr7URL, "-post"}, c.then...)...)
			if code != 0 || len(f.posted) != 1 || strings.Count(out, "language  ") != 1 || !strings.Contains(out, "language  "+c.line+"\n") {
				t.Errorf("code %d, %d posts, want 0, one post and the line of %q:\n%s", code, len(f.posted), c.line, out)
			}
			if saved := strings.Contains(out, "posting it, no new review"); saved != (c.calls == 1) {
				t.Errorf("posted the saved result: %v:\n%s", saved, out)
			}
			if n := len(testutil.ReadCalls(t, f.record)); n != c.calls {
				t.Errorf("%d calls to claude, want %d", n, c.calls)
			}
		})
	}
}

func TestLanguageText(t *testing.T) {
	for want, l := range map[string]review.ReviewLanguage{
		"Vietnamese (auto: from the pull request)":            {Used: "Vietnamese", Setting: "auto", Source: review.LanguageUnset},
		"vi (from -lang)":                                     {Used: "vi", Setting: "vi", Source: review.LanguageFromOverride},
		"vi (from .github/pr-review.yml)":                     {Used: "vi", Setting: "vi", Source: review.LanguageFromRepository},
		"vi (from PR_REVIEW_LANG)":                            {Used: "vi", Setting: "vi", Source: review.LanguageFromDefault},
		"English (auto, set by -lang: from the pull request)": {Used: "English", Setting: "auto", Source: review.LanguageFromOverride},
		"English (auto: the review named no usable language)": {Used: "English", Setting: "auto", Source: review.LanguageUnset, Fallback: true},
		"auto": {Setting: "auto", Source: review.LanguageUnset}, // a skipped Round
	} {
		if got := languageText(l); got != want {
			t.Errorf("languageText = %q, want %q", got, want)
		}
	}
}

// TestLanguageChoice is the table of what -lang and PR_REVIEW_LANG ask for:
// every flag × variable has its outcome, "<Override>/<Default>" ("" for an
// empty slot) or the start of the error. review.TestLanguageCombinations goes
// on from there.
func TestLanguageChoice(t *testing.T) {
	const badFlag, badVariable = "-lang: language", "PR_REVIEW_LANG: language"
	flags := []struct {
		name, value string
		set         bool
	}{{"not given", "", false}, {"given but empty", "", true}, {"blank", " ", true}, {"auto", "Auto", true},
		{"valid", " vi", true}, {"invalid", "v1", true}}
	variables := []struct{ name, value string }{{"not set", ""}, {"blank", " \t"}, {"auto", "AUTO"}, {"valid", "pt-BR "}, {"invalid", "pt_BR"}}
	outcomes := map[string][]string{ // by flag, one per variable
		"not given":       {"/", "/", "/auto", "/pt-BR", badVariable},
		"given but empty": {badFlag, badFlag, badFlag, badFlag, badFlag},
		"blank":           {badFlag, badFlag, badFlag, badFlag, badFlag},
		"auto":            {"auto/", "auto/", "auto/auto", "auto/pt-BR", badVariable},
		"valid":           {"vi/", "vi/", "vi/auto", "vi/pt-BR", badVariable},
		"invalid":         {badFlag, badFlag, badFlag, badFlag, badFlag},
	}
	for _, f := range flags {
		if len(outcomes[f.name]) != len(variables) {
			t.Fatalf("flag %s: %d outcomes, want %d", f.name, len(outcomes[f.name]), len(variables))
		}
		for i, v := range variables {
			c, err := languageChoice(f.value, f.set, v.value)
			got := c.Override.String() + "/" + c.Default.String()
			if err != nil {
				got = err.Error()
			}
			if want := outcomes[f.name][i]; got != want && (err == nil || !strings.HasPrefix(got, want)) {
				t.Errorf("flag %s, variable %s: %s, want %s", f.name, v.name, got, want)
			}
		}
	}
}
