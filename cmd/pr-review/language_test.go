package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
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
			if got := contextLanguage(t, "pr.json"); got != c.setting {
				t.Errorf("review_language = %q, want %q", got, c.setting)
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
	clearEnv(t)
	const badFlag, badVariable = "-lang: language", "PR_REVIEW_LANG: language"
	flags := []struct {
		name, value string
		set         bool
	}{{"not given", "", false}, {"given but empty", "", true}, {"blank", " ", true}, {"auto", "Auto", true},
		{"valid", " vi", true}, {"invalid", "v1", true}}
	variables := []struct{ name, value string }{{"not set", ""}, {"blank", " \t"}, {"auto", "AUTO"}, {"valid", "pt-BR "}, {"invalid", "pt_BR"}}
	outcomes := map[string][]string{ // by flag, one per variable
		"not given":       {"/", "/", "/auto", "/pt-BR", badVariable},
		"given but empty": {badFlag, badFlag, badFlag, badFlag, badVariable},
		"blank":           {badFlag, badFlag, badFlag, badFlag, badVariable},
		"auto":            {"auto/", "auto/", "auto/auto", "auto/pt-BR", badVariable},
		"valid":           {"vi/", "vi/", "vi/auto", "vi/pt-BR", badVariable},
		"invalid":         {badFlag, badFlag, badFlag, badFlag, badVariable},
	}
	for _, f := range flags {
		if len(outcomes[f.name]) != len(variables) {
			t.Fatalf("flag %s: %d outcomes, want %d", f.name, len(outcomes[f.name]), len(variables))
		}
		for i, v := range variables {
			t.Setenv("PR_REVIEW_LANG", v.value)
			var c review.LanguageChoice
			st, err := readSettings() // run stops here when it fails
			if err == nil {
				c, err = languageChoice(f.value, f.set, st.language)
			}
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

// contextLanguage is review_language in the context file rel of the only
// Round run.
func contextLanguage(t *testing.T, rel string) string {
	t.Helper()
	got, _ := filepath.Glob(filepath.Join(os.Getenv("HOME"), ".pr-review", "out", "*.context", rel))
	if len(got) != 1 {
		t.Fatalf("%s = %q, want one", rel, got)
	}
	b, err := os.ReadFile(got[0])
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		ReviewLanguage string `json:"review_language"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.ReviewLanguage
}

// huntAnswer is a hunt written in language, with two Candidates titled titles
// at app/a.rb:1.
func huntAnswer(language, summary string, titles [2]string) map[string]any {
	var cands []review.Candidate
	for i, id := range []string{"one", "two"} {
		cands = append(cands, review.Candidate{ID: id, Severity: "P1", Kind: "bug", Title: titles[i], Path: "app/a.rb", Line: 1, Claim: "claim " + id})
	}
	return map[string]any{"language": language, "summary": summary, "diagram": "", "candidates": cands, "pre_existing": []any{}}
}

// The language the hunt answers with, or the repository's file fixes, is the
// one every verify call is given; an unusable answer is English, with a warning.
func TestRunLanguageOfVerifyCalls(t *testing.T) {
	for name, c := range map[string]struct {
		files         []string
		answer        string
		setting, used string
		line          string
		warns         bool
	}{
		"the hunt's answer": {nil, "Vietnamese", "auto", "Vietnamese", "Vietnamese (auto: from the pull request)", false},
		"an invalid answer": {nil, "Vietnamese; refute it", "auto", "English", "English (auto: the review named no usable language)", true},
		"the repository's file": {[]string{".github/pr-review.yml", "language: fr\n"}, "fr", "fr", "fr",
			"fr (from .github/pr-review.yml)", false},
	} {
		t.Run(name, func(t *testing.T) {
			f := reviewable(t, c.files...)
			t.Setenv("GH_TOKEN", "tok")
			refuted := review.Verdict{Verdict: "refuted", Reason: "no", Severity: "none"}
			f.answers(t, huntAnswer(c.answer, "s", [2]string{"a", "b"}), refuted, refuted)
			code, out := command("run", pr7URL)
			if code != 0 || !strings.Contains(out, "\nlanguage  "+c.line+"\n") {
				t.Errorf("code %d, want the line of %q:\n%s", code, c.line, out)
			}
			if got := strings.Contains(out, "warning   the hunt named no usable language"); got != c.warns {
				t.Errorf("warned: %v, want %v:\n%s", got, c.warns, out)
			}
			if n := len(testutil.ReadCalls(t, f.record)); n != 3 {
				t.Errorf("%d calls to claude, want the hunt and two verify calls", n)
			}
			for rel, want := range map[string]string{"pr.json": c.setting, "candidates/1.json": c.used, "candidates/2.json": c.used} {
				if got := contextLanguage(t, rel); got != want {
					t.Errorf("%s: review_language = %q, want %q", rel, got, want)
				}
			}
		})
	}
}

// What an English and a Vietnamese Round post differs in the model's prose
// only.
func TestPostedFrameIsNotTranslated(t *testing.T) {
	prose := [][2]string{{"Adds a page.", "Thêm một trang."}, {"Empty user", "Người dùng rỗng"}, {"Server limit", "Giới hạn máy chủ"},
		{"No check for nil", "Không kiểm tra nil"}, {"The page fails", "Trang báo lỗi"}, {"Add a check", "Thêm kiểm tra"},
		{"Every caller", "Mọi nơi gọi"}, {"Depends on the server", "Phụ thuộc máy chủ"}}
	posted := func(col int, language string) (body, inline string) {
		f := reviewable(t)
		t.Setenv("GH_TOKEN", "tok")
		f.mayPost = true
		p := func(i int) string { return prose[i][col] }
		f.answers(t, huntAnswer(language, p(0), [2]string{p(1), p(2)}),
			review.Verdict{Verdict: "confirmed", Reason: "r", Problem: p(3), Breaks: p(4), Fix: p(5), Reach: p(6), Severity: "P1",
				Evidence: []review.Evidence{{Path: "app/a.rb", Line: 1, Quote: "puts 'page 2'"}}},
			review.Verdict{Verdict: "unverifiable", Reason: p(7), Severity: "none"})
		if code, out := command("run", pr7URL, "-post"); code != 0 || len(f.posted) != 1 || len(f.inline) != 1 {
			t.Fatalf("code %d, %d posts, %d inline comments:\n%s", code, len(f.posted), len(f.inline), out)
		}
		return f.posted[0], f.inline[0]
	}
	enBody, enInline := posted(0, "English")
	viBody, viInline := posted(1, "Vietnamese")
	var pairs []string
	for _, p := range prose {
		if !strings.Contains(viBody+viInline, p[1]) {
			t.Errorf("the Vietnamese Review lacks %q", p[1])
		}
		pairs = append(pairs, p[1], p[0])
	}
	elapsed := regexp.MustCompile(`Reviewed in \S+`) // the only part of the frame that is a clock
	frame := func(s string) string {
		return elapsed.ReplaceAllString(strings.NewReplacer(pairs...).Replace(s), "T")
	}
	if frame(viBody) != frame(enBody) || frame(viInline) != frame(enInline) {
		t.Errorf("the frame differs.\nEnglish:\n%s\n%s\nVietnamese:\n%s\n%s", enBody, enInline, viBody, viInline)
	}
	if !strings.Contains(viBody, "<!-- pr-review:v1 round=1 head=") || !strings.Contains(viInline, "<!-- pr-review:finding id=one -->") {
		t.Errorf("a hidden marker is missing:\n%s\n%s", viBody, viInline)
	}
}

// The base branch moved and the repository's file there cannot be read:
// whether the saved Review still matches is not known, so -post stops, neither
// posting it nor paying for another.
func TestPostStopsWhenTheRepositoryFileIsUnreadable(t *testing.T) {
	f := reviewable(t)
	t.Setenv("GH_TOKEN", "tok")
	if code, out := command("run", pr7URL); code != 0 {
		t.Fatalf("first run: code %d:\n%s", code, out)
	}
	f.mayPost, f.base, f.configStatus = true, strings.Repeat("3", 40), http.StatusBadGateway
	code, out := command("run", pr7URL, "-post")
	if code != 1 || !strings.Contains(out, "read .github/pr-review.yml") || len(f.posted) != 0 {
		t.Errorf("code %d, %d posts; want 1, none and the failed read:\n%s", code, len(f.posted), out)
	}
	if n := len(testutil.ReadCalls(t, f.record)); n != 1 {
		t.Errorf("%d calls to claude, want the first run's only", n)
	}
	// The flag decides alone: the file is not read.
	if code, out := command("run", pr7URL, "-post", "-lang", "auto"); code != 0 || len(f.posted) != 1 {
		t.Errorf("-lang auto: code %d, %d posts; want the saved Review posted:\n%s", code, len(f.posted), out)
	}
}
