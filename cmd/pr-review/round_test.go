package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oNguyenNgocTrung/pr-review/internal/testutil"
	"github.com/oNguyenNgocTrung/pr-review/review"
)

// bareRepo makes <base>/<name>.git with two commits, the second changing
// app/a.rb, and returns both commits. files are more files of both, as path
// then content.
func bareRepo(t *testing.T, base, name string, files ...string) (first, second string) {
	t.Helper()
	src := t.TempDir()
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", src, "-c", "user.name=t", "-c", "user.email=t@example.com",
			"-c", "commit.gpgsign=false"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
			// One date for all: a companion is read as of the reviewed commit's.
			"GIT_AUTHOR_DATE=2026-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2026-01-01T00:00:00Z")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(content string) string {
		if err := os.MkdirAll(filepath.Join(src, "app"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, "app", "a.rb"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", "app/a.rb")
		git("commit", "-qm", "change")
		return git("rev-parse", "HEAD")
	}
	git("init", "-q", "-b", "main")
	for i := 0; i+1 < len(files); i += 2 {
		p := filepath.Join(src, files[i])
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(files[i+1]), 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", files[i])
	}
	first, second = commit("puts 'page 1'\n"), commit("puts 'page 2'\n")
	bare := filepath.Join(base, name+".git")
	git("clone", "-q", "--bare", src, bare)
	for _, k := range []string{"uploadpack.allowFilter", "uploadpack.allowAnySHA1InWant"} {
		if out, err := exec.Command("git", "-C", bare, "config", k, "true").CombinedOutput(); err != nil {
			t.Fatalf("git config: %v: %s", err, out)
		}
	}
	return first, second
}

// TestRunWithBuiltinPrompts runs a whole Round through the command, with a
// fake GitHub, local repositories and a fake claude, from a directory that
// holds no prompts. PR_REVIEW_REPOS unset, a companion is refused; listed, it
// is loaded. PR_REVIEW_PROMPTS_DIR replaces the built-in prompts.
func TestRunWithBuiltinPrompts(t *testing.T) {
	record := reviewable(t).record
	t.Setenv("GH_TOKEN", "tok-under-test")

	// runs the command and returns its output and the call it made to claude.
	round := func() (string, testutil.Call) {
		t.Helper()
		if err := os.RemoveAll(record + ".calls"); err != nil {
			t.Fatal(err)
		}
		code, out := command("run", "-repo", "acme/app", "-pr", "7", "-companion", "acme/api:api")
		if code != 0 {
			t.Fatalf("code %d:\n%s", code, out)
		}
		calls := testutil.ReadCalls(t, record)
		if len(calls) != 1 {
			t.Fatalf("%d calls to claude, want the hunt only", len(calls))
		}
		return out, calls[0]
	}
	systemPrompt := func(c testutil.Call) string {
		return c.Args[slices.Index(c.Args, "--append-system-prompt")+1]
	}

	out, call := round()
	if sys := systemPrompt(call); !strings.HasPrefix(sys, "You are the first stage of a pull request review.") ||
		!strings.Contains(sys, "Lessons from past misses") {
		t.Errorf("system prompt is not the built-in one: %.200q", sys)
	}
	if strings.Contains(strings.Join(append(call.Args, call.Env...), "\n"), "tok-under-test") {
		t.Error("the token reached the claude process")
	}
	if !strings.Contains(out, `companion "api" not loaded: "repository not allowed"`) {
		t.Errorf("a companion outside PR_REVIEW_REPOS was not refused:\n%s", out)
	}

	t.Setenv("PR_REVIEW_REPOS", "acme/api")
	dir := t.TempDir()
	for name, text := range map[string]string{"SKILL.md": "---\nmax-budget: 1\n---\nMy hunt.\n", "verify.md": "v", "recheck.md": "r"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PR_REVIEW_PROMPTS_DIR", dir)
	out, call = round()
	if sys := systemPrompt(call); sys != "My hunt.\n" {
		t.Errorf("system prompt = %.200q, want the one of PR_REVIEW_PROMPTS_DIR", sys)
	}
	if !strings.Contains(out, `companion "api" acme/api@`) {
		t.Errorf("the companion on PR_REVIEW_REPOS was not loaded:\n%s", out)
	}
}

// pullRequest7 is what reviewable sets up.
type pullRequest7 struct {
	record    string   // of the calls to claude, see testutil.ReadCalls
	mayPost   bool     // else a request that only -post makes fails the test
	posted    []string // the bodies
	postedAt  []time.Time
	inline    []string   // the bodies of all inline comments posted
	base      string     // the base commit GitHub gives
	mu        sync.Mutex // held to read and write what changes while a command runs
	head      string     // the head commit GitHub gives; see push
	state     string     // "" is open
	merged    bool
	reads     int           // of the pull request
	onRead    func(n int)   // called before the answer to the n-th read, when set
	down      bool          // GitHub answers a read of the pull request with an error
	repo      string        // the bare repository of acme/app
	postTakes time.Duration // how long GitHub takes to answer a post
	// configStatus is the answer to a read of the base commit's .github; 0:
	// the read fails the test.
	configStatus int
	broken       string // a request, such as "GET /user", that is answered with status 502
	loginStatus  int    // the answer to the read of the token's user; 0: its login
	badPosts     int    // so many posts are answered with an error first
	badPost      int    // the status of that answer; 0: 502
	downStatus   int    // the status of an answer when down is set; 0: 502
	refusal      string // the body of every answer with an error status
	login        string // of the token's user; "": me
	address      string // of every Review; "": see reviewURL
	// onPost runs before the answer to a post, when set; ctx is that of the
	// request, done once nobody waits for the answer.
	onPost func(ctx context.Context)
	// waiting runs once, before the next Review is taken, when set.
	waiting func()
	// onRefused is told of a request that is not for this GitHub (elsewhere) or
	// that it cannot answer, which then fails; without it, the test does.
	onRefused func(r *http.Request, elsewhere bool)
	token     string // the only one accepted, when set
	discussion
}

// discussion is what is written on the pull request beside the Reviews.
type discussion struct {
	comments     []comment         // inline: those of the posted Reviews and the replies to them
	conversation []comment         // of the pull request itself
	lastID       int64             // of a comment
	access       map[string]string // a login's permission as GitHub gives it; absent: 404
	accessStatus int               // the answer to a read of any permission, when set
	asked        []string          // the logins whose permission was read
	talkRead     int               // reads of conversation
	answerStatus int               // the answer to a post of a reply, when set
	replied      []comment         // the replies the command posted
}

// comment is one as GitHub holds it. replyTo is 0 for one that starts a thread.
type comment struct {
	id, review, replyTo int64
	login, kind, body   string
	at                  string // <path>:<line>, of an inline comment of a Review
}

// reviewID and reviewURL are those of the n-th Review posted, from 1.
func reviewID(n int) int64   { return int64(4 + n) }
func reviewURL(n int) string { return fmt.Sprintf("%s#r%d", pr7URL, reviewID(n)) }

// talkTime is when the comment with this id was written, or the Review posted
// that took it.
func talkTime(id int64) time.Time { return time.Date(2026, 1, 2, 0, 0, int(id), 0, time.UTC) }

func (c comment) json() map[string]any {
	v := map[string]any{"id": c.id, "body": c.body, "user": map[string]any{"login": c.login, "type": c.kind},
		"created_at": talkTime(c.id)}
	if c.review != 0 {
		v["pull_request_review_id"] = c.review
	}
	if c.replyTo != 0 {
		v["in_reply_to_id"] = c.replyTo
	}
	return v
}

// add gives c an id and appends it to one of the lists. f.mu is held.
func (d *discussion) add(to *[]comment, c comment) int64 {
	d.lastID++
	c.id = d.lastID
	*to = append(*to, c)
	return c.id
}

func commentsJSON(cs []comment) []any {
	out := []any{}
	for _, c := range cs {
		out = append(out, c.json())
	}
	return out
}

// push adds a commit that appends a line to app/a.rb and makes it the head.
func (f *pullRequest7) push(t *testing.T) {
	t.Helper()
	f.pushChange(t, func(src string) {
		file := filepath.Join(src, "app", "a.rb")
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		text = fmt.Appendf(text, "puts 'page %d'\n", bytes.Count(text, []byte("\n"))+2)
		if err := os.WriteFile(file, text, 0o644); err != nil {
			t.Fatal(err)
		}
	})
}

// pushChange adds a commit with what change does to the files under src, and
// makes it the head.
func (f *pullRequest7) pushChange(t *testing.T, change func(src string)) {
	t.Helper()
	src := filepath.Join(t.TempDir(), "src")
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("clone", "-q", f.repo, src)
	change(src)
	git("-C", src, "add", ".")
	git("-C", src, "commit", "-qm", "more")
	git("-C", src, "push", "-q", "origin", "main")
	head := git("-C", src, "rev-parse", "HEAD")
	f.change(func() { f.head = head })
}

// reviews are the bodies posted so far.
func (f *pullRequest7) reviews() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.posted)
}

// change changes what GitHub answers, also while a command runs.
func (f *pullRequest7) change(by func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	by()
}

// answers makes claude answer the hunt with data and the verify call of
// candidates/<n>.json with verdicts[n-1]. A recheck call then has no answer
// until one is added (see recheckAnswers).
func (f *pullRequest7) answers(t *testing.T, data map[string]any, verdicts ...review.Verdict) {
	t.Helper()
	dir := t.TempDir()
	writeAnswer(t, dir, "hunt.json", data)
	for i, v := range verdicts {
		writeAnswer(t, dir, fmt.Sprintf("verify-%d.json", i+1), v)
	}
	t.Setenv("FAKECLAUDE_OUTCOME_DIR", dir)
}

// recheckAnswers makes claude answer the recheck call of prior/<n>.json with
// rechecks[n]. Call it after answers.
func (f *pullRequest7) recheckAnswers(t *testing.T, rechecks ...review.Recheck) {
	t.Helper()
	for i, r := range rechecks {
		writeAnswer(t, os.Getenv("FAKECLAUDE_OUTCOME_DIR"), fmt.Sprintf("recheck-%d.json", i), r)
	}
}

// writeAnswer writes a success Outcome with data as dir/name.
func writeAnswer(t *testing.T, dir, name string, data any) {
	t.Helper()
	b, err := json.Marshal(map[string]any{"status": "success", "summary": "done", "data": data})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// reviewable makes pull request 7 of acme/app ready to review: a fake GitHub,
// local remotes of acme/app and acme/api, a fake claude whose hunt finds
// nothing and writes in Vietnamese, a HOME of its own and an empty working
// directory. files are more files of acme/app (see bareRepo).
func reviewable(t *testing.T, files ...string) *pullRequest7 {
	t.Helper()
	clearEnv(t)
	f := &pullRequest7{}
	remotes := t.TempDir()
	base, head := bareRepo(t, remotes, "acme/app", files...)
	f.base, f.head, f.repo = base, head, filepath.Join(remotes, "acme/app.git")
	bareRepo(t, remotes, "acme/api")
	fakeGitHub(t, remotes, func(w http.ResponseWriter, r *http.Request) {
		const pull = "/repos/acme/app/pulls/7"
		var v any
		f.mu.Lock()
		broken, refusal := f.broken, f.refusal
		f.mu.Unlock()
		refuse := func(status int) {
			w.WriteHeader(status)
			io.WriteString(w, refusal)
		}
		switch what := r.Method + " " + r.URL.Path; {
		case f.onRefused != nil && r.URL.Host != "": // asked as a proxy
			f.onRefused(r, true)
			refuse(http.StatusForbidden)
			return
		case f.token != "" && r.Header.Get("Authorization") != "Bearer "+f.token:
			refuse(http.StatusUnauthorized)
			return
		case what == broken:
			refuse(http.StatusBadGateway)
			return
		case what == "GET "+pull:
			f.mu.Lock()
			if f.reads++; f.onRead != nil {
				f.onRead(f.reads)
			}
			state, merged, head, down, status := f.state, f.merged, f.head, f.down, cmp.Or(f.downStatus, http.StatusBadGateway)
			f.mu.Unlock()
			if down {
				refuse(status)
				return
			}
			v = map[string]any{"number": 7, "state": cmp.Or(state, "open"), "merged": merged, "title": "T",
				"base": map[string]any{"ref": "main", "sha": f.base}, "head": map[string]any{"sha": head}}
		case f.configStatus != 0 && what == "GET /repos/acme/app/contents/.github":
			refuse(f.configStatus)
			return
		case f.mayPost && what == "GET /user":
			f.mu.Lock()
			status := f.loginStatus
			f.mu.Unlock()
			if status != 0 {
				refuse(status)
				return
			}
			v = map[string]any{"login": cmp.Or(f.login, "me")}
		case f.mayPost && what == "GET "+pull+"/reviews":
			reviews := []any{}
			for i, body := range f.reviews() {
				reviews = append(reviews, map[string]any{"id": reviewID(i + 1), "html_url": cmp.Or(f.address, reviewURL(i+1)), "body": body, "submitted_at": f.postedAt[i],
					"user": map[string]any{"login": cmp.Or(f.login, "me"), "type": "User"}})
			}
			v = reviews
		case f.mayPost && what == "GET "+pull+"/comments":
			f.mu.Lock()
			v = commentsJSON(f.comments)
			f.mu.Unlock()
		case f.mayPost && what == "GET /repos/acme/app/issues/7/comments":
			f.mu.Lock()
			f.talkRead++
			v = commentsJSON(f.conversation)
			f.mu.Unlock()
		case f.mayPost && strings.HasPrefix(what, "GET /repos/acme/app/collaborators/"):
			login := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/acme/app/collaborators/"), "/permission")
			f.mu.Lock()
			f.asked = append(f.asked, login)
			permission, status := f.access[login], f.accessStatus
			f.mu.Unlock()
			if permission == "" && status == 0 {
				status = http.StatusNotFound
			}
			if status != 0 {
				refuse(status)
				return
			}
			v = map[string]any{"permission": permission}
		case f.mayPost && r.Method == "POST" && strings.HasPrefix(r.URL.Path, pull+"/comments/"):
			var root int64
			var b struct{ Body string }
			json.NewDecoder(r.Body).Decode(&b)
			if _, err := fmt.Sscanf(r.URL.Path, pull+"/comments/%d/replies", &root); err != nil {
				t.Errorf("unexpected request %s", what)
			}
			f.mu.Lock()
			status := f.answerStatus
			if status == 0 {
				c := comment{replyTo: root, login: "me", kind: "User", body: b.Body}
				c.id = f.add(&f.comments, c)
				f.replied = append(f.replied, c)
				v = c.json()
			}
			f.mu.Unlock()
			if status != 0 {
				refuse(status)
				return
			}
		case f.mayPost && what == "POST "+pull+"/reviews":
			var b struct {
				Body     string
				Comments []struct {
					Path, Body string
					Line       int
				}
			}
			json.NewDecoder(r.Body).Decode(&b)
			f.mu.Lock()
			if f.badPosts > 0 {
				f.badPosts--
				status := cmp.Or(f.badPost, http.StatusBadGateway)
				f.mu.Unlock()
				refuse(status)
				return
			}
			if f.waiting != nil {
				f.waiting()
				f.waiting = nil
			}
			f.lastID++
			f.posted, f.postedAt = append(f.posted, b.Body), append(f.postedAt, talkTime(f.lastID))
			for _, c := range b.Comments {
				f.inline = append(f.inline, c.Body)
				f.add(&f.comments, comment{review: reviewID(len(f.posted)), login: "me", kind: "User", body: c.Body,
					at: fmt.Sprintf("%s:%d", c.Path, c.Line)})
			}
			n, posting := len(f.posted), f.onPost
			f.mu.Unlock()
			if posting != nil {
				posting(r.Context())
			}
			time.Sleep(f.postTakes)
			v = map[string]any{"id": reviewID(n), "html_url": cmp.Or(f.address, reviewURL(n))}
		case f.onRefused != nil:
			f.onRefused(r, false)
			refuse(http.StatusNotFound)
			return
		default:
			t.Errorf("unexpected request %s", what)
		}
		json.NewEncoder(w).Encode(v)
	})

	outcome := filepath.Join(t.TempDir(), "outcome.json")
	if err := os.WriteFile(outcome, []byte(`{"status":"success","summary":"done","data":
		{"language":"Vietnamese","summary":"Prints 2.","diagram":"","candidates":[],"pre_existing":[]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	var bin string
	bin, f.record = testutil.FakeClaudeRecording(t)
	t.Setenv("FAKECLAUDE_OUTCOME_FILE", outcome)
	t.Setenv("CLAUDE_BIN", bin)
	t.Setenv("PR_REVIEW_MIN_FREE_MB", "1")
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	return f
}

// With no settings, both the hunt and the verify call run on this model. It is
// written out so that a change of the default is deliberate.
func TestRunDefaultModels(t *testing.T) {
	const model = "claude-opus-5-6"
	f := reviewable(t)
	t.Setenv("GH_TOKEN", "tok")
	refuted := review.Verdict{Verdict: "refuted", Reason: "no", Severity: "none"}
	f.answers(t, huntAnswer("English", "s", [2]string{"a", "b"}), refuted, refuted)
	if code, out := command("run", pr7URL); code != 0 {
		t.Fatalf("code %d:\n%s", code, out)
	}
	calls := testutil.ReadCalls(t, f.record)
	if len(calls) != 3 {
		t.Fatalf("%d calls to claude, want the hunt and two verify calls", len(calls))
	}
	for i, stage := range []string{"hunt", "verify", "verify"} {
		args := calls[i].Args
		if got := args[slices.Index(args, "--model")+1]; got != model {
			t.Errorf("call %d (%s): --model %q, want %q", i+1, stage, got, model)
		}
	}
}

// A later Round prints its recheck calls as their own count, and names the
// Transcripts of all three kinds of call.
func TestRunPrintsTheStagesOfALaterRound(t *testing.T) {
	f := reviewable(t)
	t.Setenv("GH_TOKEN", "tok")
	f.mayPost = true
	quote := func(line int, text string) []review.Evidence {
		return []review.Evidence{{Path: "app/a.rb", Line: line, Quote: text}}
	}
	confirmed := review.Verdict{Verdict: "confirmed", Severity: "P1", Reason: "r", Problem: "p", Breaks: "b", Fix: "f", Reach: "GET /",
		Evidence: quote(1, "puts 'page 2'")}
	f.answers(t, huntAnswer("English", "s", [2]string{"Wrong page", "No newline"}), confirmed, confirmed)
	code, out := command("run", pr7URL, "-post")
	if code != 0 || len(f.posted) != 1 || !strings.Contains(out, "\nstages    3 (1 hunt, 0 recheck, 2 verify), 0 failed\n") {
		t.Fatalf("round 1: code %d, %d Reviews:\n%s", code, len(f.posted), out)
	}

	f.push(t)
	hunt := huntAnswer("English", "s", [2]string{"", ""})
	hunt["candidates"] = []review.Candidate{{ID: "three", Severity: "P1", Kind: "bug", Title: "Skips page 4", Path: "app/a.rb", Line: 2, Claim: "c"}}
	f.answers(t, hunt, review.Verdict{Verdict: "refuted", Reason: "r", Severity: "none"})
	open := review.Recheck{Status: "open", Reason: "r", Path: "app/a.rb", Line: 1, Evidence: quote(1, "puts 'page 2'")}
	f.recheckAnswers(t, open, open)
	code, out = command("run", pr7URL)
	if code != 0 || !strings.Contains(out, "\nstages    4 (1 hunt, 2 recheck, 1 verify), 0 failed\n") {
		t.Fatalf("round 2: code %d:\n%s", code, out)
	}
	_, names, _ := strings.Cut(out, "\ntranscripts ")
	names, _, _ = strings.Cut(names, "\n")
	prefix, ok := strings.CutSuffix(names, ".{hunt,recheck-<n>,verify-<n>}.jsonl")
	if !ok {
		t.Fatalf("transcripts %s", names)
	}
	for _, n := range []string{"hunt", "recheck-0", "recheck-1", "verify-1"} {
		if _, err := os.Stat(prefix + "." + n + ".jsonl"); err != nil {
			t.Error(err)
		}
	}
}

func TestRunRefusesImpossibleRepo(t *testing.T) {
	clearEnv(t)
	t.Setenv("GH_TOKEN", "")
	for _, repo := range []string{"", "app", "acme/", "/app", "acme/app/x", "acme/*", "acme/..", "a_b/app", "acme/app#1"} {
		for _, args := range [][]string{{"run", "-pr", "1"}, {"cases"}} {
			var out bytes.Buffer
			code := run(context.Background(), append(args, "-repo", repo), &out, &out)
			if code != 1 || !strings.Contains(out.String(), "-repo must be owner/repo") {
				t.Errorf("%v -repo %q: code %d, %s", args, repo, code, out.String())
			}
		}
	}
}
