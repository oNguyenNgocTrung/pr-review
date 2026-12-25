package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oNguyenNgocTrung/pr-review/review"
)

var (
	refuted   = review.Verdict{Verdict: "refuted", Reason: "no", Severity: "none"}
	confirmed = review.Verdict{Verdict: "confirmed", Severity: "P1", Reason: "r", Problem: "p", Breaks: "b", Fix: "f", Reach: "GET /",
		Evidence: []review.Evidence{{Path: "app/a.rb", Line: 1, Quote: "puts 'page 2'"}}}
)

// durationRe matches a time as the output prints it.
var durationRe = regexp.MustCompile(`\b(\d+h)?(\d+m)?\d+(\.\d+)?(ms|s)\b`)

// timeless replaces every time in s, which differs from Round to Round.
func timeless(s string) string { return durationRe.ReplaceAllString(s, "<time>") }

// outFolder is where the Rounds of a test keep their files.
func outFolder(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(home, ".pr-review", "out")
}

// A Round says on stderr what it does, a line for each step in the order they
// happen, and prints on stdout what it always did.
func TestRunShowsProgress(t *testing.T) {
	f := reviewable(t)
	t.Setenv("GH_TOKEN", "tok")
	f.answers(t, huntAnswer("English", "s", [2]string{"a", "b"}), confirmed, refuted)
	code, stdout, stderr := streams("run", pr7URL)
	if code != 0 {
		t.Fatalf("code %d:\n%s%s", code, stdout, stderr)
	}
	transcripts := filepath.Join(outFolder(t), review.Target{Owner: "acme", Repo: "app", Number: 7, SHA: f.head}.Key(1))
	want := []string{
		"fetch     started",
		"fetch     done, <time>",
		"prepare   started",
		"prepare   done, <time>",
		"hunt      started, transcript " + transcripts + ".hunt.jsonl",
		"hunt      done: 2 Candidates, <time>, $0.01",
		"verify    started, 2 calls",
		"verify    1/2 done: confirmed, <time>, $0.01",
		"verify    1/2 started, transcript " + transcripts + ".verify-1.jsonl",
		"verify    2/2 done: rejected, <time>, $0.01",
		"verify    2/2 started, transcript " + transcripts + ".verify-2.jsonl",
		"verify    done, <time>",
		"save      started",
		"save      done, <time>",
	}
	got := strings.Split(strings.TrimSuffix(timeless(stderr), "\n"), "\n")
	at := func(line string) int { return slices.Index(got, line) }
	for n := range 2 { // the calls run together, but each starts before it ends
		if done, started := want[7+2*n], want[8+2*n]; at(started) > at(done) {
			t.Errorf("%q comes after %q", started, done)
		}
	}
	if len(got) == len(want) {
		slices.Sort(got[7:11])
	}
	if !slices.Equal(got, want) {
		t.Errorf("stderr:\n%s\nwant\n%s", stderr, strings.Join(want, "\n"))
	}
	if strings.ContainsAny(stderr, "\r\x1b") {
		t.Errorf("control characters where there is no terminal: %q", stderr)
	}
	if !strings.HasPrefix(stdout, "target    acme/app#7@") {
		t.Errorf("stdout:\n%s", stdout)
	}
}

// -quiet turns progress off, and that changes nothing else.
func TestRunQuiet(t *testing.T) {
	f := reviewable(t)
	t.Setenv("GH_TOKEN", "tok")
	f.answers(t, huntAnswer("English", "s", [2]string{"a", "b"}), confirmed, refuted)
	saved := func() map[string]string {
		files := map[string]string{}
		err := filepath.WalkDir(outFolder(t), func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := os.ReadFile(p)
			files[p] = string(b)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return files
	}
	// What a Round measures differs from one Round to the next.
	measuredRe := regexp.MustCompile(`("[a-z_]*_ms"|"DurationMS"): \d+`)
	same := func(s string) string { return timeless(measuredRe.ReplaceAllString(s, "$1: 0")) }

	code, stdout, stderr := streams("run", pr7URL)
	files := saved()
	if code != 0 || stderr == "" || len(files) < 5 {
		t.Fatalf("code %d, %d files, stderr %q:\n%s", code, len(files), stderr, stdout)
	}
	quietCode, quietStdout, quietStderr := streams("run", "-quiet", pr7URL)
	if quietCode != code || quietStderr != "" {
		t.Errorf("-quiet: code %d, want %d; stderr %q, want none", quietCode, code, quietStderr)
	}
	if same(quietStdout) != same(stdout) {
		t.Errorf("stdout with -quiet:\n%s\nwithout:\n%s", quietStdout, stdout)
	}
	quietFiles := saved()
	if len(quietFiles) != len(files) {
		t.Errorf("%d files with -quiet, %d without", len(quietFiles), len(files))
	}
	for p, content := range files {
		if same(quietFiles[p]) != same(content) {
			t.Errorf("%s with -quiet:\n%s\nwithout:\n%s", p, quietFiles[p], content)
		}
	}
}

// signsOfLife sets how often they are shown, and the silence they tell.
func signsOfLife(t *testing.T, every, silence time.Duration) {
	t.Helper()
	oldStatus, oldLine, oldSilent := statusEvery, lineEvery, silentAfter
	statusEvery, lineEvery, silentAfter = every, every, silence
	t.Cleanup(func() { statusEvery, lineEvery, silentAfter = oldStatus, oldLine, oldSilent })
}

// onTerminal makes every stderr a terminal of that many columns.
func onTerminal(t *testing.T, columns int) {
	t.Helper()
	old := terminalColumns
	terminalColumns = func(io.Writer) (int, bool) { return columns, true }
	t.Cleanup(func() { terminalColumns = old })
}

// events makes every call to claude print these stream events first.
func events(t *testing.T, lines ...string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKECLAUDE_EVENTS_FILE", p)
}

// await fails the test when c is not closed soon.
func await(t *testing.T, c <-chan struct{}, what string) {
	t.Helper()
	awaitFor(t, 5*time.Second, c, what)
}

func awaitFor(t *testing.T, d time.Duration, c <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(d):
		t.Fatalf("waited %s for %s", d, what)
	}
}

func matching(pattern, text string) []string {
	return regexp.MustCompile(`(?m)^`+pattern+`$`).FindAllString(text, -1)
}

// A call that sends nothing goes on, and its signs of life say for how long.
func TestRunShowsASilentCall(t *testing.T) {
	reviewable(t)
	t.Setenv("GH_TOKEN", "tok")
	t.Setenv("FAKECLAUDE_SLEEP_MS", "1500")
	signsOfLife(t, 200*time.Millisecond, 600*time.Millisecond)
	code, stdout, stderr := streams("run", pr7URL)
	if code != 0 || !strings.Contains(stdout, "\nmarkdown  ") {
		t.Fatalf("code %d:\n%s%s", code, stdout, stderr)
	}
	if len(matching(`hunt      \d+s, 1 turn`, stderr)) == 0 {
		t.Errorf("no sign of life without a silence:\n%s", stderr)
	}
	if len(matching(`hunt      \d+s, 1 turn, no output for 1s`, stderr)) == 0 {
		t.Errorf("no sign of life tells the silence:\n%s", stderr)
	}
}

// firstVerifyCallTakes makes the verify call of the first Candidate send that
// many events first, one every 200 ms. Call it after answers.
func firstVerifyCallTakes(t *testing.T, events int) {
	t.Helper()
	steps := strings.TrimSuffix(strings.Repeat("0,0;", events), ";")
	if err := os.WriteFile(filepath.Join(os.Getenv("FAKECLAUDE_OUTCOME_DIR"), "verify-1.usage"), []byte(steps), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The signs of life of calls that run together are one line with their number.
func TestRunCountsParallelCalls(t *testing.T) {
	for concurrency, want := range map[string][]string{
		"1": {`verify    0/2 done, 1 running, \d+s`, `verify    1/2 done, 1 running, \d+s`},
		"2": {`verify    0/2 done, 2 running, \d+s`, `verify    1/2 done, 1 running, \d+s`},
	} {
		f := reviewable(t)
		t.Setenv("GH_TOKEN", "tok")
		t.Setenv("FAKECLAUDE_SLEEP_MS", "600")
		t.Setenv("PR_REVIEW_VERIFY_CONCURRENCY", concurrency)
		f.answers(t, huntAnswer("English", "s", [2]string{"a", "b"}), refuted, refuted)
		firstVerifyCallTakes(t, 5) // so it ends last when both run at once
		signsOfLife(t, 100*time.Millisecond, time.Minute)
		code, _, stderr := streams("run", pr7URL)
		if code != 0 {
			t.Fatalf("code %d:\n%s", code, stderr)
		}
		lives := matching(`verify    \d+/\d+ done, .*`, stderr)
		if len(lives) == 0 {
			t.Fatalf("%s at once: no signs of life:\n%s", concurrency, stderr)
		}
		for _, w := range want {
			if len(matching(w, stderr)) == 0 {
				t.Errorf("%s at once: no line %q:\n%s", concurrency, w, stderr)
			}
		}
		if last := lives[len(lives)-1]; len(matching(want[len(want)-1], last)) == 0 {
			t.Errorf("%s at once: the last sign of life is %q, want %q", concurrency, last, want[len(want)-1])
		}
	}
}

// Of several calls, the one silent longest gives the silence.
func TestRunShowsTheLongestSilence(t *testing.T) {
	f := reviewable(t)
	t.Setenv("GH_TOKEN", "tok")
	t.Setenv("FAKECLAUDE_SLEEP_MS", "1800")
	f.answers(t, huntAnswer("English", "s", [2]string{"a", "b"}), refuted, refuted)
	firstVerifyCallTakes(t, 9) // the second is silent meanwhile
	signsOfLife(t, 50*time.Millisecond, 700*time.Millisecond)
	code, _, stderr := streams("run", pr7URL)
	both := matching(`verify    0/2 done, 2 running, .*`, stderr)
	first := slices.IndexFunc(both, func(l string) bool { return strings.Contains(l, "no output for") })
	if code != 0 || first < 0 {
		t.Fatalf("code %d, no silence of a call beside one that sends:\n%s", code, stderr)
	}
	// The silent call ends with an event, its answer, and still counts as running
	// for a moment after it: the last lines may rightly tell no silence.
	silent := both[first:]
	for len(silent) > 0 && !strings.Contains(silent[len(silent)-1], "no output for") {
		silent = silent[:len(silent)-1]
	}
	if len(silent) < 6 {
		t.Errorf("only %d lines tell a silence, too few to judge:\n%s", len(silent), stderr)
	}
	for _, l := range silent {
		if !strings.Contains(l, "no output for") {
			t.Errorf("the silence is that of another call: %q after %q", l, both[first])
		}
	}
}

// The line of a failed call says why, and the Round goes on without it.
func TestRunShowsAFailedCall(t *testing.T) {
	f := reviewable(t)
	t.Setenv("GH_TOKEN", "tok")
	f.answers(t, huntAnswer("English", "s", [2]string{"a", "b"}), refuted) // none for the second
	code, _, stderr := streams("run", pr7URL)
	if code != 0 || len(matching(`verify    1/2 done: rejected, .*`, stderr)) != 1 ||
		len(matching(`verify    2/2 failed: .*claude exited 1: .*verify-2\.json is not readable JSON, \d+s`, stderr)) != 1 ||
		len(matching(`verify    done, \d+s`, stderr)) != 1 {
		t.Errorf("code %d, stderr:\n%s", code, stderr)
	}
}

// A reason is one line, whatever Claude wrote in it, and cannot move the cursor.
func TestRunShowsTheReasonOnOneLine(t *testing.T) {
	f := reviewable(t)
	t.Setenv("GH_TOKEN", "tok")
	f.answers(t, huntAnswer("English", "s", [2]string{"a", "b"}), refuted, refuted)
	answer := `{"status":"failure","summary":"sum","error":{"code":"C","message":"one\n\ttwo\u001b[2J three","retryable":false}}`
	if err := os.WriteFile(filepath.Join(os.Getenv("FAKECLAUDE_OUTCOME_DIR"), "verify-2.json"), []byte(answer), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := streams("run", pr7URL)
	want := "\nverify    2/2 failed: claude reported a failure: C: one two?[2J three (sum), <time>, $0.01\n"
	if code != 0 || !strings.Contains(timeless(stderr), want) {
		t.Errorf("code %d, want the line %q:\n%q", code, want, stderr)
	}
}

func TestRunShowsAFailedHunt(t *testing.T) {
	f := reviewable(t)
	t.Setenv("GH_TOKEN", "tok")
	f.answers(t, map[string]any{"candidates": "none"})
	code, stdout, stderr := streams("run", pr7URL)
	if code != 1 || stdout != "" || len(matching(`hunt      failed: hunt: .*`, stderr)) != 1 ||
		strings.Contains(stderr, "save") || !strings.Contains(stderr, "\nerror: ") {
		t.Errorf("code %d, stdout %q, stderr:\n%s", code, stdout, stderr)
	}
}

func TestRunShowsAFailedFetch(t *testing.T) {
	f := reviewable(t)
	t.Setenv("GH_TOKEN", "tok")
	if err := os.RemoveAll(f.repo); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := streams("run", pr7URL)
	if code != 1 || !strings.HasPrefix(timeless(stderr), "fetch     started\nfetch     failed, <time>\nerror: ") {
		t.Errorf("code %d, stderr:\n%s", code, stderr)
	}
}

// A later Round rechecks first, and says what became of each Finding.
func TestRunShowsRecheckAndPost(t *testing.T) {
	f := reviewable(t)
	f.mayPost = true
	t.Setenv("GH_TOKEN", "tok")
	f.answers(t, huntAnswer("English", "s", [2]string{"a", "b"}), confirmed, confirmed)
	code, _, stderr := streams("run", "-post", pr7URL)
	if code != 0 || !strings.HasSuffix(timeless(stderr), "\nsave      done, <time>\npost      started\npost      done, <time>\n") {
		t.Fatalf("round 1: code %d, stderr:\n%s", code, stderr)
	}
	f.push(t)
	none := huntAnswer("English", "s", [2]string{})
	none["candidates"] = []any{}
	f.answers(t, none)
	f.recheckAnswers(t, review.Recheck{Status: "fixed", Reason: "r", Evidence: confirmed.Evidence},
		review.Recheck{Status: "fixed", Reason: "without a quote"}) // which leaves it open
	code, _, stderr = streams("run", pr7URL)
	if code != 0 || strings.Contains(stderr, "verify") || strings.Contains(stderr, "post") {
		t.Fatalf("round 2: code %d, stderr:\n%s", code, stderr)
	}
	last := -1
	for _, want := range []string{"\nprepare   done, <time>\n", "\nrecheck   started, 2 calls\n", "\nrecheck   done, <time>\n",
		"\nhunt      started, ", "\nhunt      done: 0 Candidates, <time>, $0.01\n"} {
		at := strings.Index(timeless(stderr), want)
		if at <= last {
			t.Errorf("%q is missing or too early:\n%s", want, stderr)
		}
		last = at
	}
	for _, want := range []string{`recheck   1/2 done: fixed, .*`, `recheck   2/2 done: open, .*`, `recheck   1/2 started, transcript .*\.recheck-0\.jsonl`} {
		if len(matching(want, stderr)) != 1 {
			t.Errorf("no line %q:\n%s", want, stderr)
		}
	}
}

// Signs of life name a tool and a path in the Workspace, and nothing else that
// Claude wrote, asked for or was given.
func TestRunShowsOnlyToolsAndPaths(t *testing.T) {
	assistant := func(id, content string) string {
		return `{"type":"assistant","message":{"id":"` + id + `","content":[` + content + `]}}`
	}
	tool := func(name, input string) string {
		return assistant("m-"+name, `{"type":"tool_use","id":"t","name":"`+name+`","input":`+input+`}`)
	}
	for name, c := range map[string]struct{ event, want string }{
		"model text":          {assistant("m1", `{"type":"thinking","thinking":"SECRET"},{"type":"text","text":"SECRET"}`), ""},
		"a file read":         {tool("Read", `{"file_path":"app/a.rb","offset":77}`), "Read app/a.rb"},
		"an absolute path":    {tool("Read", `{"file_path":"$WORKSPACE/app/a.rb"}`), "Read app/a.rb"},
		"a folder searched":   {tool("Grep", `{"pattern":"SECRET","path":"app","glob":"SECRET"}`), "Grep app"},
		"a search everywhere": {tool("Glob", `{"pattern":"SECRET"}`), "Glob"},
		"a path outside":      {tool("Read", `{"file_path":"/home/SECRET/key"}`), "Read"},
		"a path above":        {tool("Read", `{"file_path":"../SECRET"}`), "Read"},
		"a command line":      {tool("Bash", `{"command":"cat SECRET","path":"SECRET","file_path":"SECRET"}`), "Bash"},
		"Bash on real paths":  {tool("Bash", `{"path":"app","file_path":"app/a.rb"}`), "Bash"},
		"a file written":      {tool("Write", `{"file_path":"SECRET","content":"SECRET"}`), "Write"},
		"a home folder":       {tool("Read", `{"file_path":"~/SECRET"}`), "Read"},
		"a user's home":       {tool("Read", `{"file_path":"~root/SECRET"}`), "Read"},
		"a sentence":          {tool("Grep", `{"path":"SECRET words of the model"}`), "Grep"},
		"a missing file":      {tool("Read", `{"file_path":"app/SECRET.rb"}`), "Read"},
		"through a file":      {tool("Read", `{"file_path":"app/a.rb/SECRET"}`), "Read"},
		"an odd file name":    {tool("Read", `{"file_path":"app/x\u202ey.rb"}`), "Read app/x?y.rb"},
		"an odd tool name":    {tool(`T\u001b[2J\r\n`, `{}`), "T?[2J??"},
		"a long tool name":    {tool(strings.Repeat("x", 5000), `{}`), strings.Repeat("x", 64) + "…"},
		"tool output": {tool("Read", `{"file_path":"app/a.rb"}`) + "\n" +
			`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t","content":"SECRET"}]}}`, "Read app/a.rb"},
	} {
		t.Run(name, func(t *testing.T) {
			reviewable(t, "app/x\u202ey.rb", "puts 1\n", "~/SECRET", "x\n")
			t.Setenv("GH_TOKEN", "tok")
			events(t, c.event)
			t.Setenv("FAKECLAUDE_SLEEP_MS", "300")
			signsOfLife(t, 50*time.Millisecond, time.Minute)
			code, _, stderr := streams("run", pr7URL)
			if code != 0 && code != 2 { // 2: a tool that is not allowed
				t.Fatalf("code %d:\n%s", code, stderr)
			}
			lives := matching(`hunt      \d+s, \d+ turns?.*`, stderr)
			want := "1 turn"
			if c.want != "" {
				want = "2 turns, " + regexp.QuoteMeta(c.want)
			}
			if len(lives) == 0 || len(matching(`hunt      \d+s, `+want, lives[len(lives)-1])) == 0 {
				t.Errorf("signs of life %q, want %q", lives, c.want)
			}
			if strings.Contains(stderr, "SECRET") {
				t.Errorf("stderr shows what it must not:\n%s", stderr)
			}
		})
	}
}

// Where there is no terminal, a sign of life has a bounded length too.
func TestRunCutsALongSignOfLife(t *testing.T) {
	long := strings.Repeat("d", 200) + "/" + strings.Repeat("e", 200) + "/a.rb"
	reviewable(t, long, "puts 1\n")
	t.Setenv("GH_TOKEN", "tok")
	events(t, `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t","name":"Read","input":{"file_path":"`+long+`"}}]}}`)
	t.Setenv("FAKECLAUDE_SLEEP_MS", "300")
	signsOfLife(t, 50*time.Millisecond, time.Minute)
	code, _, stderr := streams("run", pr7URL)
	lives := matching(`hunt      \d+s, 2 turns, Read d+.*`, stderr)
	if code != 0 || len(lives) == 0 {
		t.Fatalf("code %d, no such sign of life:\n%s", code, stderr)
	}
	if n := len([]rune(lives[0])); n != 201 || !strings.HasSuffix(lives[0], "d…") {
		t.Errorf("a sign of life of %d characters, want 200 and the mark of a cut:\n%s", n, lives[0])
	}
}

// Turns are counted as Claude Code counts them for its limit: a tool call each,
// however many are in one message, and one more.
func TestRunCountsTurns(t *testing.T) {
	reviewable(t)
	t.Setenv("GH_TOKEN", "tok")
	call := `{"type":"tool_use","id":"t","name":"Glob","input":{}}`
	events(t, `{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"x"}]}}`,
		`{"type":"assistant","message":{"id":"m1","content":[`+call+`,`+call+`]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t","content":"x"}]}}`,
		`{"type":"assistant","message":{"id":"m2","content":[`+call+`]}}`,
		`{"type":"assistant","message":{"id":"m3","content":[{"type":"text","text":"x"}]}}`)
	t.Setenv("FAKECLAUDE_SLEEP_MS", "500")
	signsOfLife(t, 100*time.Millisecond, time.Minute)
	if code, _, stderr := streams("run", pr7URL); code != 0 || len(matching(`hunt      \d+s, 4 turns, Glob`, stderr)) == 0 {
		t.Errorf("code %d, want 4 turns:\n%s", code, stderr)
	}
}

const eraseLineRe = `\r\x1b\[K`

// screen is what a terminal shows of s: the lines that stayed, then the one
// the cursor is on.
func screen(t *testing.T, s string) []string {
	t.Helper()
	lines := []string{""}
	for s != "" {
		last := &lines[len(lines)-1]
		switch {
		case strings.HasPrefix(s, "\r\x1b[K"):
			*last, s = "", s[4:]
		case s[0] == '\n':
			lines, s = append(lines, ""), s[1:]
		case s[0] == '\r' || s[0] == '\x1b':
			t.Fatalf("control characters at %q", s)
		default:
			*last, s = *last+s[:1], s[1:]
		}
	}
	return lines
}

// On a terminal the signs of life leave nothing behind, whether the Round
// ends or is interrupted.
func TestRunOnATerminal(t *testing.T) {
	for _, interrupted := range []bool{false, true} {
		reviewable(t)
		t.Setenv("GH_TOKEN", "tok")
		t.Setenv("FAKECLAUDE_SLEEP_MS", "600")
		onTerminal(t, 200)
		signsOfLife(t, 50*time.Millisecond, time.Minute)
		stderr := &alertWriter{text: "1 turn", seen: make(chan struct{})}
		ctx, interrupt := context.WithCancel(context.Background())
		defer interrupt()
		if interrupted {
			t.Setenv("FAKECLAUDE_SLEEP_MS", "20000")
			go func() { <-stderr.seen; interrupt() }()
		}
		code := run(ctx, []string{"run", pr7URL}, io.Discard, stderr)
		if (code != 0) != interrupted {
			t.Fatalf("interrupted %v: code %d:\n%s", interrupted, code, stderr.String())
		}
		if !regexp.MustCompile(eraseLineRe + `hunt      \d+s, 1 turn`).MatchString(stderr.String()) {
			t.Fatalf("interrupted %v: no status line: %q", interrupted, stderr.String())
		}
		lines := screen(t, stderr.String())
		if last := lines[len(lines)-1]; last != "" {
			t.Errorf("interrupted %v: %q is left on the terminal", interrupted, last)
		}
		if shown := strings.Join(lines, "\n"); strings.Contains(shown, "1 turn") {
			t.Errorf("interrupted %v: a status line stayed:\n%s", interrupted, shown)
		} else if interrupted && !strings.Contains(shown, "\nhunt      failed: canceled, ") {
			t.Errorf("the interrupted call has no line:\n%s", shown)
		}
	}
}

// alertWriter keeps what is written and closes seen at the first text.
type alertWriter struct {
	all   bytes.Buffer
	text  string
	seen  chan struct{}
	found bool
}

func (w *alertWriter) Write(p []byte) (int, error) {
	if !w.found && strings.Contains(string(p), w.text) {
		w.found = true
		close(w.seen)
	}
	return w.all.Write(p)
}

func (w *alertWriter) String() string { return w.all.String() }

// The command has lines and signs of life of its own, for a time when no call
// runs, and with -quiet they are nothing.
func TestProgressOfTheCommand(t *testing.T) {
	onTerminal(t, 30)
	signsOfLife(t, 20*time.Millisecond, time.Minute)
	stderr := &alertWriter{text: "2 left", seen: make(chan struct{})}
	p := startProgress(context.Background(), stderr)
	left := 4
	p.line("watch", "started")
	end := p.alive("watch", func() string { left--; return fmt.Sprintf("%d left, and more than fits", left) })
	await(t, stderr.seen, "the second sign of life")
	end()
	time.Sleep(100 * time.Millisecond)
	p.line("watch", "done")
	p.stop()
	got := stderr.String()
	if !strings.HasPrefix(got, "watch     started\n"+eraseLine+"watch     3 left, and more th"+eraseLine+"watch     2 left, ") {
		t.Errorf("wrote %q", got)
	}
	if want := []string{"watch     started", "watch     done", ""}; !slices.Equal(screen(t, got), want) {
		t.Errorf("left on the terminal: %q, want %q", screen(t, got), want)
	}

	var quiet *progress
	quiet.line("watch", "started")
	quiet.alive("watch", func() string { return "x" })()
	quiet.step("post")(nil)
	if quiet.observer() != nil {
		t.Error("a Round reports although nobody listens")
	}
}

// slowGit makes every git fetch take that long.
func slowGit(t *testing.T, seconds string) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	slow := script(t, "git", `case " $* " in *" fetch "*) sleep `+seconds+`;; esac; exec '`+git+`' "$@"`)
	t.Setenv("PATH", filepath.Dir(slow)+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// A phase without a call is seen to be alive too.
func TestRunShowsAPhaseWithoutCalls(t *testing.T) {
	for _, terminal := range []bool{false, true} {
		f := reviewable(t)
		f.mayPost, f.postTakes = true, 700*time.Millisecond
		t.Setenv("GH_TOKEN", "tok")
		slowGit(t, "0.7")
		signsOfLife(t, 100*time.Millisecond, time.Minute)
		if terminal {
			onTerminal(t, 200)
		}
		// Both streams on one screen, as a person sees them.
		code, all := command("run", "-post", pr7URL)
		if code != 0 || len(f.posted) != 1 {
			t.Fatalf("terminal %v: code %d, %d Reviews:\n%s", terminal, code, len(f.posted), all)
		}
		for _, phase := range []string{"fetch     ", "post      "} {
			life := regexp.MustCompile(`(?m)^` + phase + `[01]s$`)
			if terminal {
				if !regexp.MustCompile(eraseLineRe + phase + `[01]s`).MatchString(all) {
					t.Errorf("no status line %q:\n%q", phase, all)
				}
				if left := strings.Join(screen(t, all), "\n"); life.MatchString(left) {
					t.Errorf("a status line stayed:\n%s", left)
				}
			} else if !life.MatchString(all) {
				t.Errorf("no sign of life %q:\n%s", phase, all)
			}
		}
	}
}

// What the command prints beside its progress never lands on a status line.
func TestPrintingBesideAStatusLine(t *testing.T) {
	onTerminal(t, 80)
	signsOfLife(t, time.Millisecond, time.Minute)
	terminal := &alertWriter{seen: make(chan struct{})} // for stdout and stderr
	p := startProgress(context.Background(), terminal)
	stdout, stderr := p.beside(terminal), p.errors(terminal)
	pause := func() { time.Sleep(3 * time.Millisecond) } // for a status line to come back
	end := p.alive("post", func() string { return "working" })
	for i := range 20 {
		pause()
		fmt.Fprintf(stdout, "warning   %d\n", i)
		pause()
		fmt.Fprintf(stderr, "error: %d\n", i)
	}
	end()
	p.stop()
	lines := screen(t, terminal.String())
	if !strings.Contains(terminal.String(), "working") || len(lines) != 41 {
		t.Fatalf("%d lines, or no status line:\n%q", len(lines), terminal.String())
	}
	for i, line := range lines {
		if want := []string{fmt.Sprintf("warning   %d", i/2), fmt.Sprintf("error: %d", i/2)}[i%2]; i < 40 && line != want {
			t.Errorf("line %d is %q, want %q", i, line, want)
		}
	}
}

// The status line is redrawn over itself, erased before a line that stays, and
// never as wide as the terminal.
func TestStatusLine(t *testing.T) {
	columns := 20
	var got []string
	s := &statusLine{w: eachWrite(func(p []byte) { got = append(got, string(p)) }), columns: func() int { return columns }}
	s.line("one")
	s.life("short")
	s.life("a status longer than the terminal")
	columns = 8
	s.life("a status longer than the terminal")
	s.life("日本語日本語")
	s.line("a line that stays is never cut")
	s.line("three")
	columns = 0
	s.life(strings.Repeat("x", 100))
	want := []string{"one\n", "\r\x1b[Kshort", "\r\x1b[Ka status longer tha", "\r\x1b[Ka statu", "\r\x1b[K日本語",
		"\r\x1b[Ka line that stays is never cut\n", "three\n", "\r\x1b[K" + strings.Repeat("x", 79)}
	if !slices.Equal(got, want) {
		t.Errorf("wrote %q, want %q", got, want)
	}
}

type eachWrite func([]byte)

func (f eachWrite) Write(p []byte) (int, error) { f(p); return len(p), nil }

// brokenWriter is a stderr that takes nothing.
type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("broken") }

// inChild is what a test runs in a process of its own: a Round whose stderr is
// the real one of that process, and which a signal can interrupt. It prints the
// exit code, then the Round's stdout. PR_REVIEW_TEST_FLAGS holds more flags of
// run. With PR_REVIEW_TEST_MAIN the child is the command itself: main prints and
// ends as it always does. See childRound.
func inChild(t *testing.T) bool {
	if os.Getenv("PR_REVIEW_TEST_CHILD") == "" {
		return false
	}
	reviewable(t)
	t.Setenv("GH_TOKEN", "tok")
	args := append([]string{"run", pr7URL}, strings.Fields(os.Getenv("PR_REVIEW_TEST_FLAGS"))...)
	if os.Getenv("PR_REVIEW_TEST_MAIN") != "" {
		os.Args = append([]string{"pr-review"}, args...)
		main()
	}
	ctx, stop := signal.NotifyContext(context.Background(), endSignals()...)
	defer stop()
	var stdout bytes.Buffer
	code := run(ctx, args, &stdout, os.Stderr)
	fmt.Printf("code %d\n%s", code, stdout.String())
	return true
}

// childRound is a command for a child of the test, whose stderr is w. It is
// killed when it does not end.
func childRound(t *testing.T, w *os.File, env ...string) (cmd *exec.Cmd, out *bytes.Buffer) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	out = &bytes.Buffer{}
	cmd = exec.CommandContext(ctx, os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = append(append(os.Environ(), "PR_REVIEW_TEST_CHILD=1"), env...)
	cmd.Stdout, cmd.Stderr, cmd.WaitDelay = out, w, time.Second
	return cmd, out
}

func TestRunWithoutAReaderOfStderr(t *testing.T) {
	if inChild(t) {
		return
	}
	// The real stderr with nobody reading it would end the process.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	defer w.Close()
	cmd, out := childRound(t, w)
	if err := cmd.Run(); err != nil || !strings.HasPrefix(out.String(), "code 0\ntarget ") {
		t.Errorf("a pipe nobody reads: %v:\n%s", err, out)
	}

	reviewable(t)
	t.Setenv("GH_TOKEN", "tok")
	var stdout bytes.Buffer
	if code := run(context.Background(), []string{"run", pr7URL}, &stdout, brokenWriter{}); code != 0 {
		t.Errorf("a writer that fails: code %d:\n%s", code, stdout.String())
	}
}

// fullPipe is a pipe that takes nothing more: it is full, and its reader does
// not read.
func fullPipe(t *testing.T) (w *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })
	for size := 64 << 10; size > 0; size /= 2 { // down to a single byte
		for {
			if err := w.SetWriteDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write(make([]byte, size)); err != nil {
				break
			}
		}
	}
	return w
}

// A stderr that takes no output holds nothing up, and Ctrl-C still works.
func TestRunWithAFullStderr(t *testing.T) {
	if inChild(t) {
		return
	}
	cmd, out := childRound(t, fullPipe(t))
	start := time.Now()
	if err := cmd.Run(); err != nil || !strings.HasPrefix(out.String(), "code 0\ntarget ") || !strings.Contains(out.String(), "\ntranscripts ") {
		t.Errorf("%v after %s:\n%s", err, time.Since(start), out)
	}

	marks := t.TempDir()
	cmd, out = childRound(t, fullPipe(t), "FAKECLAUDE_SLEEP_MS=50000", "FAKECLAUDE_MARK_DIR="+marks)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for i := 0; !there(filepath.Join(marks, "marks")); i++ {
		if i == 300 {
			t.Errorf("the hunt did not start in 30s")
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	start = time.Now()
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil || !strings.HasPrefix(out.String(), "code 1\n") || time.Since(start) > 20*time.Second {
		t.Errorf("interrupted: %v after %s:\n%s", err, time.Since(start), out)
	}
}

// pausedWriter takes nothing until it is resumed.
type pausedWriter struct {
	resume chan struct{}
	all    bytes.Buffer
}

func (w *pausedWriter) Write(p []byte) (int, error) {
	<-w.resume
	return w.all.Write(p)
}

// While stderr takes nothing, lines wait up to a bound, and those over it are
// counted. An error of the command is not lost: it waits for stderr.
func TestProgressWhileStderrIsPaused(t *testing.T) {
	signsOfLife(t, 5*time.Millisecond, time.Minute)
	w := &pausedWriter{resume: make(chan struct{})}
	p := startProgress(context.Background(), w)
	stderr := p.errors(w)
	end := p.alive("watch", func() string { return "alive" })
	for i := range maxQueued + 50 {
		p.line("line", fmt.Sprint(i+1))
	}
	time.Sleep(50 * time.Millisecond)
	end()
	written := make(chan struct{})
	go func() {
		fmt.Fprintln(stderr, "error: x")
		close(written)
	}()
	select {
	case <-written:
		t.Error("the error did not wait")
	case <-time.After(1500 * time.Millisecond):
	}
	close(w.resume)
	await(t, written, "the error, once stderr takes output")
	p.line("watch", "done")
	p.stop()
	got := strings.Split(strings.TrimSuffix(w.all.String(), "\n"), "\n")
	if n := strings.Count(w.all.String(), "alive"); n > 1 {
		t.Errorf("%d signs of life waited", n)
	}
	if got[0] == labelled("watch", "alive") { // the one on its way when it stopped
		got = got[1:]
	}
	shown := 0
	for shown < len(got) && got[shown] == labelled("line", fmt.Sprint(shown+1)) {
		shown++
	}
	rest := []string{fmt.Sprintf("progress  %d lines not shown: standard error took no output", maxQueued+50-shown), "error: x", "watch     done"}
	if shown < maxQueued-1 || shown > maxQueued+1 || !slices.Equal(got[shown:], rest) {
		t.Errorf("%d lines, then %q, want about %d, then %q", shown, got[shown:], maxQueued, rest)
	}
}
