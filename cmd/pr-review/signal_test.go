package main

import (
	"bytes"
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
)

// signalled is a childRound that gets a signal while it runs.
type signalled struct {
	cmd    *exec.Cmd
	out    *bytes.Buffer
	stderr string // the file it writes to
	marks  string // the file of the fake Claude's marks
}

// startSignalled starts a childRound, under nohup or not. Neither it nor a
// Claude call of it outlives the test. Its temporary files are in a folder of the
// test, since a child that a signal kills, or that runs main, removes none.
func startSignalled(t *testing.T, nohup bool, env ...string) *signalled {
	t.Helper()
	// A hangup that is ignored here, as when the tests run under nohup, would be
	// ignored in the child too. One that is caught here is not.
	caught := make(chan os.Signal, 1)
	signal.Notify(caught, syscall.SIGHUP)
	t.Cleanup(func() { signal.Stop(caught) })

	dir := t.TempDir()
	s := &signalled{stderr: filepath.Join(dir, "stderr"), marks: filepath.Join(dir, "marks")}
	w, err := os.Create(s.stderr)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	s.cmd, s.out = childRound(t, w, append(env, "FAKECLAUDE_MARK_DIR="+dir, "TMPDIR="+dir)...)
	if nohup { // what it does, but for moving the output of a terminal to a file
		s.cmd.Args = append([]string{"sh", "-c", `trap "" HUP; exec "$@"`, "sh"}, s.cmd.Args...)
		s.cmd.Path = "/bin/sh"
	}
	if err := s.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = s.cmd.Process.Kill()
		_ = s.cmd.Wait()
		for _, pid := range s.claudes() {
			_ = syscall.Kill(-pid, syscall.SIGKILL) // each leads a group of its own
		}
	})
	return s
}

// claudes are the process ids of the Claude calls that run.
func (s *signalled) claudes() (pids []int) {
	marks, _ := os.ReadFile(s.marks)
	for _, m := range matching(`start \d+`, string(marks)) {
		pid, err := strconv.Atoi(strings.TrimPrefix(m, "start "))
		if err == nil && syscall.Kill(pid, 0) == nil {
			pids = append(pids, pid)
		}
	}
	return pids
}

// shows waits until text is in file.
func (s *signalled) shows(t *testing.T, file, text string) {
	t.Helper()
	for i := 0; ; i++ {
		b, _ := os.ReadFile(file)
		if strings.Contains(string(b), text) {
			return
		}
		if i == 1000 {
			t.Fatalf("waited 20s for %q:\n%s", text, b)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// send sends sig to the command, and only to it.
func (s *signalled) send(t *testing.T, sig os.Signal) {
	t.Helper()
	if err := s.cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
}

// folderRe matches the folder of an absolute path.
var folderRe = regexp.MustCompile(`/\S*/`)

// ends waits until the command has ended by itself, checks that it left no
// Claude call running, and returns what it wrote, without what differs from
// Round to Round.
func (s *signalled) ends(t *testing.T) (stdout, stderr string) {
	t.Helper()
	if err := s.cmd.Wait(); err != nil {
		t.Errorf("the command did not end by itself: %v", err)
	}
	if pids := s.claudes(); len(pids) > 0 {
		t.Errorf("the command has ended, and its Claude call still runs: process %d", pids)
	}
	b, err := os.ReadFile(s.stderr)
	if err != nil {
		t.Fatal(err)
	}
	same := func(s string) string { return folderRe.ReplaceAllString(timeless(s), "") }
	return same(s.out.String()), same(string(b))
}

// huntGets sends sig to the command in the middle of a hunt.
func huntGets(t *testing.T, sig os.Signal, nohup bool, flags string) (stdout, stderr string) {
	t.Helper()
	s := startSignalled(t, nohup, "PR_REVIEW_TEST_FLAGS="+flags, "FAKECLAUDE_SLEEP_MS=50000")
	s.shows(t, s.marks, "start ")
	s.send(t, sig)
	return s.ends(t)
}

// A terminal that closes during a Round stops it as Ctrl-C does, and its Claude
// call with it.
func TestHangupDuringARound(t *testing.T) {
	if inChild(t) {
		return
	}
	for flags, code := range map[string]string{"": "code 1\n", "-watch": "code 0\n"} {
		stdout, stderr := huntGets(t, syscall.SIGHUP, false, flags)
		wantStdout, wantStderr := huntGets(t, os.Interrupt, false, flags)
		if !strings.HasPrefix(stdout, code) || stdout != wantStdout || stderr != wantStderr {
			t.Errorf("run %s, after a hangup:\n%s%s\nafter an interrupt:\n%s%s", flags, stdout, stderr, wantStdout, wantStderr)
		}
	}
}

// A terminal that closes ends the wait of a watch at once: childRound gives up
// before the minute between two requests is over.
func TestHangupWhileAWatchWaits(t *testing.T) {
	if inChild(t) {
		return
	}
	s := startSignalled(t, false, "PR_REVIEW_TEST_FLAGS=-watch")
	s.shows(t, s.stderr, "watch     waiting for a push since ")
	s.send(t, syscall.SIGHUP)
	stdout, stderr := s.ends(t)
	if !strings.HasPrefix(stdout, "code 0\ntarget ") || !strings.HasSuffix(stderr, "\nwatch     stopped after 1 Round: interrupted\n") {
		t.Errorf("after a hangup:\n%s%s", stdout, stderr)
	}
}

// The other tests give a Round a context of their own; this one runs main, with
// the one it makes.
func TestHangupOfTheCommandItself(t *testing.T) {
	if inChild(t) {
		return
	}
	s := startSignalled(t, false, "PR_REVIEW_TEST_MAIN=1", "PR_REVIEW_TEST_FLAGS=-watch", "FAKECLAUDE_SLEEP_MS=50000")
	s.shows(t, s.marks, "start ")
	s.send(t, syscall.SIGHUP)
	stdout, stderr := s.ends(t)
	if stdout != "" || !strings.HasSuffix(stderr, "\nwatch     stopped after 1 Round: interrupted\n") {
		t.Errorf("after a hangup:\n%s%s", stdout, stderr)
	}
}

// Under nohup a Round outlives its terminal, and Ctrl-C still stops it.
func TestHangupUnderNohup(t *testing.T) {
	if inChild(t) {
		return
	}
	round := func(hangup bool) (stdout, stderr, saved string) {
		out := t.TempDir()
		s := startSignalled(t, true, "PR_REVIEW_TEST_FLAGS=-out "+out, "FAKECLAUDE_SLEEP_MS=4000")
		if hangup {
			s.shows(t, s.marks, "start ")
			s.send(t, syscall.SIGHUP)
			if len(s.claudes()) != 1 {
				t.Error("the hunt was over before the hangup, or is stopped")
			}
		}
		stdout, stderr = s.ends(t)
		reviews, _ := filepath.Glob(filepath.Join(out, "*.md"))
		if len(reviews) != 1 {
			t.Fatalf("%d Reviews:\n%s%s", len(reviews), stdout, stderr)
		}
		review, err := os.ReadFile(reviews[0])
		if err != nil {
			t.Fatal(err)
		}
		return stdout, stderr, timeless(string(review))
	}
	stdout, stderr, saved := round(true)
	wantStdout, wantStderr, wantSaved := round(false)
	if !strings.HasPrefix(stdout, "code 0\ntarget ") || stdout != wantStdout || stderr != wantStderr || saved != wantSaved {
		t.Errorf("after a hangup:\n%s%s%s\nwithout:\n%s%s%s", stdout, stderr, saved, wantStdout, wantStderr, wantSaved)
	}

	if stdout, stderr := huntGets(t, os.Interrupt, true, ""); !strings.HasPrefix(stdout, "code 1\n") {
		t.Errorf("after an interrupt:\n%s%s", stdout, stderr)
	}
}
