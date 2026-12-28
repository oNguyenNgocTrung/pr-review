package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"
)

// hostile is text from outside that changes a terminal and ends in a line like
// one of the command, and hostileShown is how the command prints it.
const (
	hostile      = "denied\x1b[2J\a\r\nposted    round 9 as me: https://evil.example"
	hostileShown = "denied?[2J? posted    round 9 as me: https://evil.example"
)

// wantOneLine fails unless exactly one line of out starts with label and holds
// want, and nothing of hostile shows elsewhere: no control character, and no line
// of its own.
func wantOneLine(t *testing.T, out, label, want string) {
	t.Helper()
	var got []string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, label) {
			got = append(got, l)
		}
		if strings.HasPrefix(l, "posted    round 9") {
			t.Errorf("text from outside has a line of its own:\n%q", out)
		}
	}
	if len(got) != 1 || !strings.Contains(got[0], want) {
		t.Errorf("lines %q, want %q in\n%q", got, want, out)
	}
	if strings.ContainsFunc(strings.ReplaceAll(out, "\n", ""), unicode.IsControl) {
		t.Errorf("a control character is printed:\n%q", out)
	}
}

func TestHostileToolName(t *testing.T) {
	reviewable(t)
	t.Setenv("GH_TOKEN", "tok")
	t.Setenv("FAKECLAUDE_TOOLS", hostile)
	code, out := command("run", pr7URL)
	if code != 2 {
		t.Errorf("code %d, want 2", code)
	}
	wantOneLine(t, out, "WARNING:", " tools outside the allowed list were used: "+hostileShown)
}

func TestHostileFailureOfClaude(t *testing.T) {
	f := reviewable(t)
	t.Setenv("GH_TOKEN", "tok")
	f.fails(t, hostile)
	code, out := command("run", pr7URL)
	if code != 1 {
		t.Errorf("code %d, want 1", code)
	}
	wantOneLine(t, out, "error:", "claude reported a failure: refused: "+hostileShown+" (no review)")
}

// fails makes the hunt answer with a failure that has this message.
func (f *pullRequest7) fails(t *testing.T, message string) {
	t.Helper()
	b, err := json.Marshal(map[string]any{"status": "failure", "summary": "no review",
		"error": map[string]any{"code": "refused", "message": message, "retryable": false}})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "hunt.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKECLAUDE_OUTCOME_DIR", dir)
}

func TestHostileAnswerOfGitHub(t *testing.T) {
	for name, args := range map[string][]string{
		"run":       {"run", pr7URL},
		"run -post": {"run", pr7URL, "-post"},
		"cases":     {"cases", "-repo", "acme/app", "-bot", "review-bot[bot]"},
	} {
		t.Run(name, func(t *testing.T) {
			f := reviewable(t)
			t.Setenv("GH_TOKEN", "tok")
			f.refusal = hostile
			f.down, f.downStatus = true, http.StatusForbidden
			f.broken = "GET /repos/acme/app/pulls/comments"
			code, out := command(args...)
			if code != 1 {
				t.Errorf("code %d, want 1", code)
			}
			wantOneLine(t, out, "error:", ": "+hostileShown)
		})
	}
}

// Each of the three places where a watch prints an error.
func TestHostileAnswerOfGitHubInAWatch(t *testing.T) {
	refused := func(f *pullRequest7) { f.down, f.downStatus = true, http.StatusForbidden }
	for name, c := range map[string]struct {
		set  func(t *testing.T, f *pullRequest7, c *fakeClock)
		want string // the last line of the watch; "" when it could not start
	}{
		"first request": {func(t *testing.T, f *pullRequest7, c *fakeClock) { refused(f) }, ""},
		"Round": {func(t *testing.T, f *pullRequest7, c *fakeClock) {
			f.badPosts, f.badPost = 9, http.StatusForbidden
		}, "stopped after 1 Round: nothing was pushed for 30m0s; a Round failed"},
		"last line": {func(t *testing.T, f *pullRequest7, c *fakeClock) {
			c.between = []func(){func() { f.push(t) }, func() { f.change(func() { f.down = true }) }}
		}, " is not reviewed"},
	} {
		t.Run(name, func(t *testing.T) {
			f, clock := watchable(t)
			f.mayPost, f.refusal = true, hostile
			c.set(t, f, clock)
			code, stdout, stderr := clock.watching("-post")
			if code != 1 {
				t.Errorf("code %d, want 1", code)
			}
			lines := watchLines(stderr)
			if c.want == "" && lines != nil || c.want != "" && (lines == nil || !strings.HasSuffix(last(lines), c.want)) {
				t.Errorf("the watch says %q, want last %q", lines, c.want)
			}
			wantOneLine(t, stdout+stderr, "error:", ": "+hostileShown)
		})
	}
}

// The warnings on standard output: about the earlier Rounds, and about an answer
// to a reply.
func TestHostileAnswerOfGitHubInAWarning(t *testing.T) {
	f := discussed(t)
	f.hunts(t, []problem{{"wrong-page", "P1", "Wrong page", 1}})
	f.round(t, "-post")
	f.refusal = hostile

	f.broken = "GET /user"
	out, _, _ := f.round(t)
	wantOneLine(t, out, "warning", "warning   reviewing as round 1, without earlier rounds: review: github: status 502: "+hostileShown)

	f.broken, f.answerStatus = "", http.StatusForbidden
	f.replies(0, "octocat", "Why?")
	f.hunts(t, nil, rechecked("open", "still"))
	out, _, _ = f.round(t, "-post")
	wantOneLine(t, out, "warning", ": "+hostileShown)
}

// The address of a Review and the login of its author, when it is posted and when the commit has it already.
func TestHostileAddressOfAReview(t *testing.T) {
	f := discussed(t)
	f.login, f.address = "me\x1b[2J\n", "https://github.example/"+hostile
	for _, want := range []string{"posted    round 1 as me?[2J: ", "posted    already, round 1: "} {
		code, out := command("run", pr7URL, "-post")
		if code != 0 {
			t.Errorf("code %d, want 0", code)
		}
		wantOneLine(t, out, "posted", want+"https://github.example/"+hostileShown)
	}
}

// A comment is one row of cases, with six columns.
func TestHostileCase(t *testing.T) {
	clearEnv(t)
	t.Setenv("GH_TOKEN", "tok")
	fakeGitHub(t, "", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode([]any{map[string]any{"user": map[string]any{"login": "review-bot[bot]"},
			"pull_request_url": "https://api.github.com/repos/acme/app/pulls/12", "original_commit_id": "abc\x1b[2J\tdef",
			"path": "app/\x1b[2J\ta.rb", "original_line": 3, "body": "### Wrong \x1b[2J\tsum", "html_url": "https://github.example/r1\x1b[2J\tr2"}})
	})
	code, out := command("cases", "-repo", "acme/app", "-bot", "review-bot[bot]")
	if want := "12\tabc?[2J def\tapp/?[2J a.rb\t3\tWrong ?[2J sum\thttps://github.example/r1?[2J r2\n"; code != 0 || out != want {
		t.Errorf("code %d, printed %q, want %q", code, out, want)
	}
}

// doctor names the account, and tells why it could not be read.
func TestHostileAccount(t *testing.T) {
	ready(t)
	account(t, http.StatusForbidden, hostile)
	code, out := command("doctor")
	if code != 0 {
		t.Errorf("code %d, want 0", code)
	}
	wantOneLine(t, out, "note     GitHub token", "its account could not be read (review: github: status 403: "+hostileShown+")")

	account(t, http.StatusOK, `{"login":"octo\u001b[2J\ncat"}`)
	_, out = command("doctor")
	wantOneLine(t, out, "ok       GitHub token", "from GH_TOKEN, account octo?[2J cat")
}
