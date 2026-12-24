package main

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// cases reads the repository it is given, whatever PR_REVIEW_REPOS lists, and
// needs neither claude nor git nor a home directory.
func TestCasesReadsTheNamedRepository(t *testing.T) {
	clearEnv(t)
	t.Setenv("GH_TOKEN", "tok")
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", "")
	var asked []string
	fakeGitHub(t, filepath.Join(t.TempDir(), "none"), func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		json.NewEncoder(w).Encode([]any{map[string]any{"user": map[string]any{"login": "review-bot[bot]"},
			"pull_request_url": "https://api.github.com/repos/acme/app/pulls/12", "original_commit_id": "abc",
			"path": "app/a.rb", "original_line": 3, "body": "### Wrong sum", "html_url": "https://github.com/acme/app/pull/12#discussion_r1"}})
	})
	for _, repos := range []string{"", "acme/api"} {
		t.Setenv("PR_REVIEW_REPOS", repos)
		asked = nil
		code, out := command("cases", "-repo", "acme/app", "-bot", "review-bot[bot]")
		want := "12\tabc\tapp/a.rb\t3\tWrong sum\thttps://github.com/acme/app/pull/12#discussion_r1\n"
		if code != 0 || out != want || !slices.Equal(asked, []string{"/repos/acme/app/pulls/comments"}) {
			t.Errorf("PR_REVIEW_REPOS=%q: code %d, asked GitHub for %q, printed %q; want %q", repos, code, asked, out, want)
		}
	}
}

// No bot is assumed: without its login, cases stops before it asks GitHub.
func TestCasesNeedsTheBot(t *testing.T) {
	clearEnv(t)
	t.Setenv("GH_TOKEN", "tok")
	noGitHub(t)
	for _, args := range [][]string{{}, {"-bot", ""}, {"-bot", " "}} {
		code, out := command(append([]string{"cases", "-repo", "acme/app"}, args...)...)
		if code != 1 || !strings.Contains(out, "-bot is required: give the login of the review bot whose comments to list, such as 'review-bot[bot]'") {
			t.Errorf("%q: code %d, %s", args, code, out)
		}
	}
}
