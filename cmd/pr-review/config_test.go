package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/oNguyenNgocTrung/pr-review/review"
)

// clearEnv unsets what the environment of the test run may set.
func clearEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"PR_REVIEW_REPOS", "PR_REVIEW_MIN_FREE_MB", "PR_REVIEW_VERIFY_CONCURRENCY",
		"PR_REVIEW_COMPANIONS", "PR_REVIEW_MODEL_HUNT", "PR_REVIEW_MODEL_VERIFY", "PR_REVIEW_PROMPTS_DIR",
		"PR_REVIEW_LANG", "USAGE_PAUSE_PERCENT", "CLAUDE_BIN", "GITHUB_TOKEN", "PR_REVIEW_DOWNLOAD_BASE"} {
		t.Setenv(k, "")
	}
}

func TestUsagePausePercent(t *testing.T) {
	for v, want := range map[string]float64{"": 95, "0": 0, "90.5": 90.5, "100": 100} {
		t.Setenv("USAGE_PAUSE_PERCENT", v)
		if got, err := usagePausePercent(); err != nil || got != want {
			t.Errorf("USAGE_PAUSE_PERCENT=%q: %v, %v, want %v", v, got, err, want)
		}
	}
	for _, v := range []string{"-1", "101", "NaN", "95%"} {
		t.Setenv("USAGE_PAUSE_PERCENT", v)
		if _, err := usagePausePercent(); err == nil {
			t.Errorf("USAGE_PAUSE_PERCENT=%q accepted", v)
		}
	}
}

func TestSettings(t *testing.T) {
	clearEnv(t)
	got, err := readSettings()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.repos) != 0 || got.minFreeBytes != 2048<<20 || got.verifyConcurrency != 0 || len(got.companions) != 0 ||
		got.models != review.DefaultModels {
		t.Errorf("defaults = %+v", got)
	}
	t.Setenv("PR_REVIEW_MIN_FREE_MB", "512")
	t.Setenv("PR_REVIEW_VERIFY_CONCURRENCY", "4")
	t.Setenv("PR_REVIEW_COMPANIONS", "o/server:srv")
	t.Setenv("PR_REVIEW_MODEL_HUNT", "opus")
	if got, err = readSettings(); err != nil {
		t.Fatal(err)
	}
	if got.minFreeBytes != 512<<20 || got.verifyConcurrency != 4 || got.models.Hunt != "opus" ||
		got.models.Verify != review.DefaultModels.Verify ||
		!slices.Equal(got.companions, []review.CompanionSpec{{Repo: "o/server", Path: "srv"}}) {
		t.Errorf("set = %+v", got)
	}
	t.Setenv("PR_REVIEW_MIN_FREE_MB", "0")
	if _, err := readSettings(); err == nil {
		t.Error("PR_REVIEW_MIN_FREE_MB=0 accepted")
	}
}

// Only the repository under review is allowed until PR_REVIEW_REPOS adds others.
func TestAllowedRepositories(t *testing.T) {
	clearEnv(t)
	for env, want := range map[string]review.Allow{
		"":                   {"acme/app"},
		" acme/api , Org/* ": {"acme/app", "acme/api", "Org/*"},
	} {
		t.Setenv("PR_REVIEW_REPOS", env)
		st, err := readSettings()
		if got := st.allowed("acme", "app"); err != nil || !slices.Equal(got, want) {
			t.Errorf("PR_REVIEW_REPOS=%q: %v, %v; want %v", env, got, err, want)
		}
	}
}

func TestVerifyConcurrencyAndCompanions(t *testing.T) {
	for v, want := range map[string]int{"": 0, "1": 1, "12": 12, " 4 ": 4} {
		t.Setenv("PR_REVIEW_VERIFY_CONCURRENCY", v)
		got, err := verifyConcurrency()
		if err != nil || got != want {
			t.Errorf("%q: %d, %v; want %d", v, got, err, want)
		}
	}
	t.Setenv("PR_REVIEW_COMPANIONS", " o/server:./srv , o/web:clients//web ,")
	got, err := envCompanions()
	want := []review.CompanionSpec{{Repo: "o/server", Path: "srv"}, {Repo: "o/web", Path: "clients/web"}}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("envCompanions = %+v, %v; want %+v", got, err, want)
	}
	for _, env := range []string{"o/server:srv, bad", "o/server:.", "o/server:./."} {
		t.Setenv("PR_REVIEW_COMPANIONS", env)
		if _, err := envCompanions(); err == nil {
			t.Errorf("PR_REVIEW_COMPANIONS=%q accepted", env)
		}
	}
}

// run names every wrong setting at once, before its first request.
func TestRunRefusesWrongSettings(t *testing.T) {
	clearEnv(t)
	noGitHub(t)
	t.Setenv("GH_TOKEN", "tok")
	prompts := t.TempDir()
	wrong := []struct{ variable, value, text string }{
		{"PR_REVIEW_COMPANIONS", "acme", "PR_REVIEW_COMPANIONS: "},
		{"PR_REVIEW_MIN_FREE_MB", "0", "PR_REVIEW_MIN_FREE_MB must be a positive number of megabytes"},
		{"PR_REVIEW_VERIFY_CONCURRENCY", "13", "PR_REVIEW_VERIFY_CONCURRENCY must be a number from 1 to 12"},
		{"PR_REVIEW_LANG", "v1", "PR_REVIEW_LANG: language"},
		{"USAGE_PAUSE_PERCENT", "101", "USAGE_PAUSE_PERCENT must be 0..100, got 101"},
		{"PR_REVIEW_PROMPTS_DIR", prompts, "review: replay: prompts: open " + prompts},
	}
	for _, w := range wrong {
		t.Setenv(w.variable, w.value)
		if code, out := command("run", prURL); code != 1 || !strings.HasPrefix(out, "error: "+w.text) {
			t.Errorf("%s=%s: code %d, want 1 and %q:\n%s", w.variable, w.value, code, w.text, out)
		}
		t.Setenv(w.variable, "")
	}
	for _, w := range wrong {
		t.Setenv(w.variable, w.value)
	}
	code, out := command("run", prURL)
	for _, w := range wrong {
		if code != 1 || !strings.Contains(out, w.text) {
			t.Errorf("all wrong: code %d, lacks %q:\n%s", code, w.text, out)
		}
	}
}
