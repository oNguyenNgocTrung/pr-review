package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/oNguyenNgocTrung/pr-review/internal/testutil"
)

// fakesText is what make fakes prints once all is ready; FOLDER is where.
const fakesText = `ready     run FOLDER/pr-review in place of pr-review: it has a fake GitHub and a fake Claude

  FOLDER/pr-review run ` + pr7URL + ` -post

In FOLDER:
  pull-request/  the files of the pull request; what they hold when pr-review asks is its head, so an edit is a push
  answers/       what Claude answers, now one P1 that it confirms: hunt.json, verify-<n>.json for the n-th Candidate, from 1,
                 and recheck-<n>.json for each Finding still open, from 0. A quote in evidence is an exact copy of a line of
                 the file, of 8 characters or more
  posted/        review-<n>.md: each Review as GitHub got it, with its inline comments
  stop           make this file to end; Ctrl-C ends too, and so do two hours. Runs that go on are ended, and the folder is removed

Variables given to pr-review reach the fake Claude: FAKECLAUDE_SLEEP_MS=20000 makes each call last 20 s.
internal/testutil/fakeclaude/main.go lists them all.
A request to another host is refused and shown here as refused; one this GitHub has no answer to, as unknown.
`

// TestFakes is no test: it is what make fakes runs, until it is told to stop.
func TestFakes(t *testing.T) {
	dir := os.Getenv("PR_REVIEW_FAKES")
	if dir == "" {
		t.Skip("make fakes runs it")
	}
	os.Remove(os.Args[0]) // make fakes built it for this run
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	defer cancel()
	ctx, stop := signal.NotifyContext(ctx, endSignals()...)
	defer stop()
	dir, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	keepFakes(ctx, t, dir, os.Stdout)
}

// keepFakes runs the fakes in dir until ctx is done or they are told to stop.
// dir is gone once t has ended.
func keepFakes(ctx context.Context, t *testing.T, dir string, out io.Writer) {
	t.Helper()
	remove, err := makeFakesFolder(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := remove(); err != nil {
			t.Error(err)
		}
	})
	// The temporary files are in it too, but for the small folder of TestMain, so
	// that a run that was killed leaves little elsewhere.
	t.Setenv("TMPDIR", filepath.Join(dir, "tmp"))
	startFakes(t, dir, out)
	fmt.Fprint(out, strings.ReplaceAll(fakesText, "FOLDER", dir))
	for ctx.Err() == nil && !there(filepath.Join(dir, "stop")) {
		select {
		case <-ctx.Done():
		case <-time.After(200 * time.Millisecond):
		}
	}
	fmt.Fprintln(out, "stopped   "+dir+" is removed")
}

// makeFakesFolder makes dir, with a folder tmp in it, in the place of one that a
// killed run left. The file .fakes marks it as made here, and is locked while the
// run lasts. Any other folder stays, and is an error.
func makeFakesFolder(dir string) (remove func() error, err error) {
	mark := filepath.Join(dir, ".fakes")
	lock := func(flags int) (*os.File, error) {
		f, err := os.OpenFile(mark, os.O_RDWR|flags, 0o644)
		if err != nil {
			return nil, err
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			f.Close()
			return nil, fmt.Errorf("the fakes run already: make the file %s to end them", filepath.Join(dir, "stop"))
		}
		return f, nil
	}
	_ = syscall.Rmdir(dir) // when it is an empty folder: os.Remove takes a file and a link too
	if there(dir) {
		old, err := lock(0)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("make fakes did not make %s: move it away", dir)
		} else if err != nil {
			return nil, err
		}
		defer old.Close()
		os.Remove(filepath.Join(dir, "pr-review"))
		if err := endRuns(filepath.Join(dir, "tmp") + "/"); err != nil {
			return nil, err
		}
		if err := os.RemoveAll(dir); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	held, err := lock(os.O_CREATE)
	if err != nil {
		return nil, err
	}
	return func() error { defer held.Close(); return os.RemoveAll(dir) }, os.Mkdir(filepath.Join(dir, "tmp"), 0o755)
}

// startFakes gives, in dir, what a person needs to run the built command by hand:
// a fake GitHub with pull request 7 of acme/app, a fake Claude that finds a P1 in
// it, and pr-review, which runs the command against them. They last as long as
// the test. It says on out which requests got no answer.
//
// The command is the real one: the linker gives it the addresses, as it gives a
// release its version. It would ignore a name that is gone, and the command would
// then ask the real GitHub, so the wrapper sends every other request to the fake
// one too, as the proxy.
func startFakes(t *testing.T, dir string, out io.Writer) {
	t.Helper()
	// discussed gives the test others: go build needs its caches and the clone.
	home := os.Getenv("HOME")
	clone, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	f := discussed(t)
	f.hunts(t, []problem{{"wrong-page", "P1", "Wrong page", 1}}, rechecked("open", "It still prints page 2."))
	files := filepath.Join(dir, "pull-request")
	if err := os.Mkdir(files, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := gitWith(f.repo, files, "reset", "-q", "--hard", "main"); err != nil {
		t.Fatal(err)
	}
	f.onRead = func(int) {
		head, err := commitFolder(f.repo, files)
		if f.down = err != nil; f.down {
			fmt.Fprintln(out, "error:", err)
			return
		}
		f.head = head
	}
	answers, posted := filepath.Join(dir, "answers"), filepath.Join(dir, "posted")
	if err := os.Rename(os.Getenv("FAKECLAUDE_OUTCOME_DIR"), answers); err != nil {
		t.Fatal(err)
	}
	if err := os.Unsetenv("FAKECLAUDE_OUTCOME_DIR"); err != nil { // it is for the wrapper to set
		t.Fatal(err)
	}
	if err := os.Mkdir(posted, 0o755); err != nil {
		t.Fatal(err)
	}
	f.token, f.configStatus = os.Getenv("GH_TOKEN"), http.StatusNotFound
	f.onRefused = func(r *http.Request, elsewhere bool) {
		if elsewhere {
			fmt.Fprintf(out, "refused   %s %s\n", r.Method, r.URL.Host)
		} else {
			fmt.Fprintf(out, "unknown   %s %s\n", r.Method, r.URL.Path)
		}
	}
	f.onPost = func(context.Context) {
		if err := f.writeLastReview(posted); err != nil {
			fmt.Fprintln(out, "error:", err)
		}
	}

	// git is not given the proxy by the command, so it gets it here.
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	proxy := strings.ReplaceAll("HTTPS_PROXY=URL https_proxy=URL HTTP_PROXY=URL http_proxy=URL ALL_PROXY=URL all_proxy=URL", "URL", githubAPI)
	git = script(t, "git", fmt.Sprintf(`%s exec '%s' "$@"`, proxy, git))
	// CLAUDE_BIN names the fake; without it, the command would look on PATH.
	if err := os.Symlink(os.Getenv("CLAUDE_BIN"), filepath.Join(filepath.Dir(git), "claude")); err != nil {
		t.Fatal(err)
	}

	built := filepath.Join(t.TempDir(), "pr-review")
	build := exec.Command("go", "build", "-o", built, "-ldflags",
		fmt.Sprintf("-X main.version=v0.0.0-fakes -X 'main.githubAPI=%s' -X 'main.remoteBase=%s'", githubAPI, remoteBase),
		"github.com/oNguyenNgocTrung/pr-review/cmd/pr-review")
	build.Dir, build.Env = clone, append(os.Environ(), "HOME="+home)
	if b, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v: %s", err, b)
	}
	wrapper := fmt.Sprintf(`#!/bin/sh
# Runs the pr-review built by make fakes, against the fakes and nothing else,
# whatever the environment holds.
unset GITHUB_TOKEN PR_REVIEW_DOWNLOAD_BASE NO_PROXY no_proxy
export GH_TOKEN='%s' CLAUDE_BIN='%s' HOME='%s' PATH='%s':"$PATH"
export %s
[ -n "$FAKECLAUDE_OUTCOME_DIR" ] || FAKECLAUDE_OUTCOME_DIR='%s'
export FAKECLAUDE_OUTCOME_DIR PR_REVIEW_MIN_FREE_MB="${PR_REVIEW_MIN_FREE_MB:-1}"
exec '%s' "$@"
`, f.token, os.Getenv("CLAUDE_BIN"), os.Getenv("HOME"), filepath.Dir(git), proxy, answers, built)
	file := filepath.Join(dir, "pr-review")
	if err := os.WriteFile(file, []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { // before any folder that a run writes to is removed
		os.Remove(file)
		if err := endRuns(built + " "); err != nil {
			t.Error(err)
		}
	})
}

// endRuns ends, with SIGTERM, each process whose command line starts with prefix,
// and waits until it has ended: after 10 seconds it is killed.
func endRuns(prefix string) error {
	for i := 0; i < 120; i++ {
		pids, err := exec.Command("pgrep", "-f", "^"+regexp.QuoteMeta(prefix)).Output()
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 { // none
			return nil
		} else if err != nil {
			return fmt.Errorf("pgrep: %w", err)
		}
		if sig, ok := map[int]syscall.Signal{0: syscall.SIGTERM, 100: syscall.SIGKILL}[i]; ok {
			for _, p := range strings.Fields(string(pids)) {
				if pid, err := strconv.Atoi(p); err == nil {
					_ = syscall.Kill(pid, sig) // it may have ended
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("a run does not end: " + prefix)
}

// gitWith runs git in the bare repository repo, with folder as its files.
func gitWith(repo, folder string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"--git-dir", repo, "--work-tree", folder, "-c", "user.name=t", "-c", "user.email=t@example.com",
		"-c", "commit.gpgsign=false", "-c", "gc.auto=0", "-c", "maintenance.auto=false"}, args...)...)
	cmd.Dir = folder
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %v: %w: %s", args, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

// commitFolder commits what folder holds, when it differs from the last commit
// of repo, and returns the last commit.
func commitFolder(repo, folder string) (head string, err error) {
	if _, err := gitWith(repo, folder, "add", "--all", "--force", "."); err != nil {
		return "", err
	}
	if changed, err := gitWith(repo, folder, "diff", "--cached", "--name-only"); err != nil {
		return "", err
	} else if changed != "" {
		if _, err := gitWith(repo, folder, "commit", "-qm", "more"); err != nil {
			return "", err
		}
	}
	return gitWith(repo, folder, "rev-parse", "HEAD")
}

// writeLastReview writes the Review posted last as review-<n>.md, with its inline
// comments below it, all as GitHub got them.
func (f *pullRequest7) writeLastReview(folder string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := len(f.posted)
	text := f.posted[n-1] + "\n"
	for _, c := range f.comments {
		if c.review == reviewID(n) {
			text += "\n---- inline comment on " + c.at + "\n" + c.body + "\n"
		}
	}
	return os.WriteFile(filepath.Join(folder, fmt.Sprintf("review-%d.md", n)), []byte(text), 0o644)
}

// wrapped runs the wrapper in dir, the way a person does after make fakes, and
// returns its exit code and all it printed.
func wrapped(t *testing.T, dir string, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(filepath.Join(dir, "pr-review"), args...)
	out, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), string(out)
}

// The built command goes through Rounds against the fakes: what verify, the
// skill, relies on.
func TestRoundsAgainstTheFakes(t *testing.T) {
	dir, said := filepath.Join(t.TempDir(), "a $x"), &strings.Builder{} // as a clone may be named
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	startFakes(t, dir, said)
	post := []string{"run", pr7URL, "-post"}

	code, out := wrapped(t, dir, post...)
	if code != 0 {
		t.Fatalf("Round 1: code %d:\n%s", code, out)
	}
	wants(t, "output 1", out, "\nposted    round 1 as me: https://github.com/acme/app/pull/7#r5\n")
	wants(t, "Review 1", readFile(t, filepath.Join(dir, "posted", "review-1.md")),
		"Merge Gate closed: 0 P0, 1 P1 open.", "\n---- inline comment on app/a.rb:1\n", "<!-- pr-review:finding id=wrong-page -->")

	code, out = wrapped(t, dir, post...)
	if posted, _ := os.ReadDir(filepath.Join(dir, "posted")); code != 0 || len(posted) != 1 || !strings.HasPrefix(out, "posted    already, round 1: https://github.com/acme/app/pull/7#r5\n") {
		t.Errorf("Round 1 again: code %d, %d Reviews posted, want 0 and 1:\n%s", code, len(posted), out)
	}

	// Editing a file of the pull request is a push.
	file := filepath.Join(dir, "pull-request", "app", "a.rb")
	if err := os.WriteFile(file, []byte(readFile(t, file)+"puts 'page 3'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out = wrapped(t, dir, post...)
	if code != 0 {
		t.Fatalf("Round 2: code %d:\n%s", code, out)
	}
	wants(t, "output 2", out, "(1 hunt, 1 recheck, 0 verify), 0 failed", "\nposted    round 2 as me: https://github.com/acme/app/pull/7#r6\n")
	wants(t, "Review 2", readFile(t, filepath.Join(dir, "posted", "review-2.md")), "Wrong page (`app/a.rb:1`) (open since round 1)")
}

// Whatever the environment holds, the command uses the token, the Claude and the
// home folder of the fakes, and a request to anywhere else is refused and said.
func TestFakesLetNothingOut(t *testing.T) {
	dir, said := t.TempDir(), &strings.Builder{}
	startFakes(t, dir, said)
	called, home, releases := filepath.Join(t.TempDir(), "called"), t.TempDir(), t.TempDir()
	latest := filepath.Join(releases, "latest", "download")
	if err := os.MkdirAll(latest, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(latest, "version.txt"), []byte("v9.9.9\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"GH_TOKEN": "real", "GITHUB_TOKEN": "real", "HOME": home,
		"CLAUDE_BIN": script(t, "claude", "touch '"+called+"'"), "PR_REVIEW_DOWNLOAD_BASE": "file://" + releases,
		"HTTPS_PROXY": "http://127.0.0.1:1", "https_proxy": "http://127.0.0.1:1", "NO_PROXY": "*", "no_proxy": "*",
		"PR_REVIEW_LANG": "vi"} {
		t.Setenv(k, v)
	}
	t.Setenv("PATH", filepath.Dir(os.Getenv("CLAUDE_BIN"))+string(os.PathListSeparator)+os.Getenv("PATH"))

	code, out := wrapped(t, dir, "run", pr7URL, "-post")
	if code != 0 || said.Len() != 0 {
		t.Errorf("a Round: code %d, and the fakes said %q, want 0 and nothing:\n%s", code, said, out)
	}
	wants(t, "output", out, "\nposted    round 1 as me: ", "language  vi (from PR_REVIEW_LANG)\n") // the user's own setting holds
	if kept, _ := os.ReadDir(home); len(kept) != 0 || there(called) {
		t.Errorf("the user's home folder has %d files, and their Claude was called: %v", len(kept), there(called))
	}

	for _, c := range []struct {
		args []string
		says string
	}{
		{[]string{"update", "-check"}, "refused   CONNECT github.com:443\n"},
		{[]string{"cases", "-repo", "acme/other", "-bot", "review-bot[bot]"}, "unknown   GET /repos/acme/other/"},
	} {
		said.Reset()
		if code, out := wrapped(t, dir, c.args...); code != 1 || !strings.HasPrefix(said.String(), c.says) {
			t.Errorf("%s: code %d, and the fakes said %q, want 1 and %q:\n%s", c.args[0], code, said, c.says, out)
		}
	}

	// The command gives git no proxy, and could look for claude by its name. What
	// the wrapper runs in its place here finds those of the fakes.
	wrapper := filepath.Join(dir, "pr-review")
	lines := strings.Split(strings.TrimSpace(readFile(t, wrapper)), "\n")
	lines[len(lines)-1] = `claude auth status --json; env -i PATH="$PATH" git ls-remote https://example.invalid/a`
	if err := os.WriteFile(wrapper, []byte(strings.Join(lines, "\n")), 0o755); err != nil {
		t.Fatal(err)
	}
	said.Reset()
	if _, out := wrapped(t, dir); said.String() != "refused   CONNECT example.invalid:443\n" || there(called) {
		t.Errorf("the fakes said %q of git, and the user's claude was called: %v:\n%s", said, there(called), out)
	}
}

// make fakes takes the place of a run that was killed, and of nothing else.
func TestFakesFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "bin", "fakes")
	remove, err := makeFakesFolder(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := makeFakesFolder(dir); err == nil || !strings.Contains(err.Error(), "run already") || !there(dir) {
		t.Errorf("a second run: %v, want an error and the folder of the first one kept", err)
	}
	if err := remove(); err != nil || there(dir) {
		t.Errorf("removed: %v, %v", !there(dir), err)
	}

	for what, put := range map[string]func() error{
		"file": func() error { return os.WriteFile(dir, nil, 0o644) },
		"link": func() error { return os.Symlink(t.TempDir(), dir) },
	} {
		if err := put(); err != nil {
			t.Fatal(err)
		}
		if _, err := makeFakesFolder(dir); err == nil || !there(dir) {
			t.Errorf("somebody's %s: %v, want an error and the %s kept", what, err, what)
		}
		os.RemoveAll(dir)
	}

	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	mine := filepath.Join(dir, "notes")
	if err := os.WriteFile(mine, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := makeFakesFolder(dir); err == nil || !there(mine) {
		t.Errorf("somebody's folder: %v, want an error and the folder kept", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".fakes"), nil, 0o644); err != nil { // no run holds it
		t.Fatal(err)
	}
	// A Round of the killed run goes on, and would make its folders again.
	program := filepath.Join(dir, "tmp", "claude")
	if err := os.Mkdir(filepath.Dir(program), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(testutil.FakeClaude(t), program); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	old := exec.CommandContext(ctx, program, "-p", "/fake sleep:60s")
	if err := old.Start(); err != nil {
		t.Fatal(err)
	}
	if remove, err = makeFakesFolder(dir); err != nil || there(mine) {
		t.Fatalf("the folder of a killed run: %v, still there: %v", err, there(mine))
	}
	if err := old.Wait(); err == nil || err.Error() != "signal: terminated" {
		t.Errorf("what still ran in it: %v, want it ended by SIGTERM", err)
	}
	if err := remove(); err != nil {
		t.Error(err)
	}
}

// The released command holds nothing that is there for tests.
func TestReleaseHoldsNoFake(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range strings.Fields(string(out)) {
		if p == "testing" || strings.Contains(p, "httptest") || strings.Contains(p, "testutil") {
			t.Errorf("the command needs %s", p)
		}
	}
	wants(t, "the list", string(out), "github.com/oNguyenNgocTrung/pr-review/cmd/pr-review\n")
}

// A stop in the middle of a Round ends the Round too, which would make its
// folders again otherwise.
func TestFakesStopDuringARound(t *testing.T) {
	testutil.FakeClaude(t) // built once for all tests, so not in the folder
	dir, marks := filepath.Join(t.TempDir(), "fakes"), t.TempDir()
	round := exec.Command(filepath.Join(dir, "pr-review"), "run", pr7URL)
	round.Env = append(os.Environ(), "FAKECLAUDE_SLEEP_MS=3000", "FAKECLAUDE_MARK_DIR="+marks)
	t.Run("fakes", func(t *testing.T) {
		ctx, stop := context.WithTimeout(context.Background(), time.Minute)
		defer stop()
		keepFakes(ctx, t, dir, writerFunc(func(p []byte) (int, error) {
			if !strings.HasPrefix(string(p), "ready ") {
				return len(p), nil
			}
			if err := round.Start(); err != nil {
				t.Error(err)
			}
			for i := 0; i < 1000 && !there(filepath.Join(marks, "marks")); i++ {
				time.Sleep(20 * time.Millisecond)
			}
			if err := os.WriteFile(filepath.Join(dir, "stop"), nil, 0o644); err != nil {
				t.Error(err)
			}
			return len(p), nil
		}))
	})
	if round.Process == nil {
		t.Fatal("no Round was started")
	}
	_ = round.Wait()
	if code := round.ProcessState.ExitCode(); code != 1 || there(dir) {
		t.Errorf("the Round ended with code %d, and the folder is still there: %v; want 1 and false", code, there(dir))
	}
}
