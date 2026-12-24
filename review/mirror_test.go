package review

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

var mirrorTarget = Target{Owner: "o", Repo: "r", Number: 7}

// assertTokenNotUnder fails if any regular file under dir up to 1 MB holds
// token or the base64 credential of its auth header. It returns how many
// files it scanned.
func assertTokenNotUnder(t *testing.T, dir, token string) int {
	t.Helper()
	needles := [][]byte{[]byte(token), []byte(authHeader(token))}
	n := 0
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		if fi.Size() > 1<<20 {
			return nil
		}
		n++
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, s := range needles {
			if bytes.Contains(b, s) {
				t.Errorf("token found in %s", p)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func hasCommit(t *testing.T, repo, sha string) bool {
	t.Helper()
	_, err := git(context.Background(), gitEnv(), "-C", repo, "cat-file", "-e", sha+"^{commit}")
	return err == nil
}

func TestMirrorSyncCreatesAndFetches(t *testing.T) {
	f := newFixture(t)
	m := Mirror{Dir: filepath.Join(t.TempDir(), "mirrors")}

	path, err := m.Sync(context.Background(), mirrorTarget, f.Repo, wsToken, f.Main2, f.Head)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if got := fixGit(t, path, "rev-parse", "--is-bare-repository"); got != "true" {
		t.Errorf("mirror is not bare: %q", got)
	}
	for _, sha := range []string{f.Main2, f.Head, f.Base} {
		if !hasCommit(t, path, sha) {
			t.Errorf("commit %s missing from the mirror", sha)
		}
	}
	for _, sha := range []string{f.Main2, f.Head} {
		if got := fixGit(t, path, "rev-parse", "refs/pr-review/"+sha); got != sha {
			t.Errorf("refs/pr-review/%s = %q", sha, got)
		}
	}
	if got := fixGit(t, path, "config", "gc.auto"); got != "0" {
		t.Errorf("gc.auto = %q, want 0", got)
	}
	if exists(path + ".lock") {
		t.Errorf("lock file left behind")
	}

	// Every sha is present: the second Sync must not fetch, so an
	// unreachable remote does not matter.
	again, err := m.Sync(context.Background(), mirrorTarget, filepath.Join(t.TempDir(), "gone.git"), wsToken, f.Head, f.Main2)
	if err != nil {
		t.Fatalf("second Sync fetched again: %v", err)
	}
	if again != path {
		t.Errorf("second Sync path = %q, want %q", again, path)
	}
}

func TestMirrorSyncPath(t *testing.T) {
	f := newFixture(t)
	dir := t.TempDir()
	path, err := Mirror{Dir: dir}.Sync(context.Background(), Target{Owner: "OwnEr", Repo: "Re.Po"}, f.Repo, "", f.Head)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if want := filepath.Join(dir, "owner", "re.po.git"); path != want {
		t.Errorf("path = %q, want %q", path, want)
	}
	if !hasCommit(t, path, f.Head) {
		t.Errorf("head missing from the mirror")
	}
}

func TestMirrorSyncRejectsEscapingTarget(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(t.TempDir(), "mirrors")
	for _, tg := range []Target{{Owner: "..", Repo: "r"}, {Owner: "", Repo: "r"}, {Owner: "o", Repo: ""}, {Owner: "a/b", Repo: "r"}} {
		if _, err := (Mirror{Dir: dir}).Sync(context.Background(), tg, f.Repo, "", f.Head); err == nil {
			t.Errorf("%+v: Sync accepted the target", tg)
		}
	}
	if exists(dir) {
		t.Errorf("mirror directory created for a rejected target")
	}
}

func TestMirrorSyncTokenNotOnDisk(t *testing.T) {
	f := newFixture(t)
	dir := t.TempDir()
	if _, err := (Mirror{Dir: dir}).Sync(context.Background(), mirrorTarget, f.Repo, wsToken, f.Main2, f.Head); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if ok, err := (Mirror{Dir: dir}).OnDefaultBranch(context.Background(), mirrorTarget, f.Repo, wsToken, f.Head); err != nil || !ok {
		t.Fatalf("OnDefaultBranch = %v, %v; want true (head is the bare clone's HEAD)", ok, err)
	}
	if n := assertTokenNotUnder(t, dir, wsToken); n == 0 {
		t.Fatal("no files scanned")
	}
	assertConfigURL(t, filepath.Join(dir, "o", "r.git"), f.Repo)
}

func TestMirrorSyncUnreachableSHA(t *testing.T) {
	f := newFixture(t)
	bad := strings.Repeat("b", 40)
	_, err := Mirror{Dir: t.TempDir()}.Sync(context.Background(), mirrorTarget, f.Repo, wsToken, f.Head, bad)
	if !errors.Is(err, ErrFetch) {
		t.Fatalf("err = %v, want ErrFetch", err)
	}
	if msg := err.Error(); !strings.Contains(msg, bad) || strings.Contains(msg, wsToken) || strings.Contains(msg, authHeader(wsToken)) {
		t.Errorf("err = %q: want the sha and no token", msg)
	}
}

func TestMirrorSyncBadSHA(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(t.TempDir(), "mirrors")
	for _, sha := range []string{"--upload-pack=touch /tmp/x", strings.ToUpper(f.Head), f.Head[:39], ""} {
		if _, err := (Mirror{Dir: dir}).Sync(context.Background(), mirrorTarget, f.Repo, "", f.Head, sha); err == nil {
			t.Errorf("Sync accepted sha %q", sha)
		}
	}
	if _, err := (Mirror{Dir: dir}).Sync(context.Background(), mirrorTarget, f.Repo, ""); err == nil {
		t.Errorf("Sync accepted no sha")
	}
	if exists(dir) {
		t.Errorf("mirror created before sha validation")
	}
}

func TestMirrorSyncConcurrent(t *testing.T) {
	f := newFixture(t)
	m := Mirror{Dir: t.TempDir()}
	var wg sync.WaitGroup
	errs := make([]error, 4)
	paths := make([]string, 4)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			paths[i], errs[i] = m.Sync(context.Background(), mirrorTarget, f.Repo, wsToken, f.Main2, f.Head)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("goroutine %d: %v", i, err)
		}
	}
	if t.Failed() {
		return
	}
	fixGit(t, paths[0], "fsck", "--no-progress")
	for _, sha := range []string{f.Main2, f.Head} {
		if !hasCommit(t, paths[0], sha) {
			t.Errorf("commit %s missing", sha)
		}
	}
}

func TestMirrorSyncStaleLock(t *testing.T) {
	f := newFixture(t)
	dir := t.TempDir()
	lock := filepath.Join(dir, "o", "r.git.lock")
	writeFixtureFile(t, dir, "o/r.git.lock", "")
	old := time.Now().Add(-31 * time.Minute)
	if err := os.Chtimes(lock, old, old); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := (Mirror{Dir: dir}).Sync(ctx, mirrorTarget, f.Repo, "", f.Head); err != nil {
		t.Fatalf("Sync with a stale lock: %v", err)
	}
	if exists(lock) {
		t.Errorf("lock file left behind")
	}
}

func TestMirrorSyncLockHeldCanceled(t *testing.T) {
	f := newFixture(t)
	dir := t.TempDir()
	writeFixtureFile(t, dir, "o/r.git.lock", "")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err := Mirror{Dir: dir}.Sync(ctx, mirrorTarget, f.Repo, "", f.Head)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the context's deadline", err)
	}
	if !exists(filepath.Join(dir, "o", "r.git.lock")) {
		t.Errorf("another holder's lock file removed")
	}
}

// hasObject reports whether the repository holds the object id, without
// fetching it.
func hasObject(t *testing.T, repo, id string) bool {
	t.Helper()
	_, err := git(context.Background(), gitEnv(), "-C", repo, "cat-file", "-e", id)
	return err == nil
}

func TestMirrorSyncIsBlobless(t *testing.T) {
	f := newFixture(t)
	path := syncMirror(t, f)
	for _, rel := range []string{"app/a.rb", "assets/logo.png", "big.txt"} {
		if hasObject(t, path, blobID(t, f, f.Head, rel)) {
			t.Errorf("blob of %s in the mirror after Sync", rel)
		}
	}
	for _, id := range []string{f.Head, f.Main2, f.Base, f.Head + "^{tree}", blobID(t, f, f.Head, "app")} {
		if !hasObject(t, path, fixGit(t, f.Repo, "rev-parse", id)) {
			t.Errorf("%s missing from the mirror", id)
		}
	}
	if got := fixGit(t, path, "config", "remote.origin.promisor"); got != "true" {
		t.Errorf("remote.origin.promisor = %q", got)
	}
}

func TestFetchBlobs(t *testing.T) {
	f := newFixture(t)
	path := syncMirror(t, f)
	ids := []string{blobID(t, f, f.Head, "app/a.rb"), blobID(t, f, f.Base, "app/old.rb")}
	if err := FetchBlobs(context.Background(), path, f.Repo, "", append(ids, ids[0])); err != nil {
		t.Fatalf("FetchBlobs: %v", err)
	}
	for _, id := range ids {
		if !hasObject(t, path, id) {
			t.Errorf("blob %s missing after FetchBlobs", id)
		}
	}
	if hasObject(t, path, blobID(t, f, f.Head, "app/new.rb")) {
		t.Errorf("a blob not asked for was fetched")
	}
	if exists(path + ".lock") {
		t.Errorf("lock file left behind")
	}
	// Every blob is present: nothing to fetch, so the remote does not matter.
	if err := FetchBlobs(context.Background(), path, filepath.Join(t.TempDir(), "gone.git"), "", ids); err != nil {
		t.Errorf("FetchBlobs of blobs already there: %v", err)
	}
	// No id: git does not run at all, not even on a mirror that is not there.
	if err := FetchBlobs(context.Background(), filepath.Join(t.TempDir(), "none.git"), "", "", nil); err != nil {
		t.Errorf("FetchBlobs of no id: %v", err)
	}
}

func TestFetchBlobsMissingRemote(t *testing.T) {
	f := newFixture(t)
	path := syncMirror(t, f)
	err := FetchBlobs(context.Background(), path, filepath.Join(t.TempDir(), "gone.git"), wsToken, []string{blobID(t, f, f.Head, "app/a.rb")})
	if !errors.Is(err, ErrFetch) {
		t.Fatalf("err = %v, want ErrFetch", err)
	}
	if strings.Contains(err.Error(), wsToken) || strings.Contains(err.Error(), authHeader(wsToken)) {
		t.Errorf("err carries the token: %v", err)
	}
}

func TestFetchBlobsRejectsBadOID(t *testing.T) {
	for _, id := range []string{"--upload-pack=touch /tmp/x", strings.Repeat("A", 40), strings.Repeat("a", 39), ""} {
		// The mirror does not exist: an error from git would name it.
		err := FetchBlobs(context.Background(), filepath.Join(t.TempDir(), "none.git"), "", "", []string{strings.Repeat("a", 40), id})
		if err == nil || !strings.Contains(err.Error(), "40 lowercase hex") {
			t.Errorf("id %q: err = %v, want a validation error", id, err)
		}
	}
}

func TestFetchBlobsTokenNotOnDisk(t *testing.T) {
	f := newFixture(t)
	dir := t.TempDir()
	path, err := Mirror{Dir: dir}.Sync(context.Background(), mirrorTarget, f.Repo, wsToken, f.Main2, f.Head)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if err := FetchBlobs(context.Background(), path, f.Repo, wsToken, []string{blobID(t, f, f.Head, "app/a.rb")}); err != nil {
		t.Fatalf("FetchBlobs: %v", err)
	}
	if n := assertTokenNotUnder(t, dir, wsToken); n == 0 {
		t.Fatal("no files scanned")
	}
	assertConfigURL(t, path, f.Repo)
}

// assertConfigURL fails unless the mirror's promisor remote is exactly url.
func assertConfigURL(t *testing.T, mirror, url string) {
	t.Helper()
	if got := fixGit(t, mirror, "config", "remote.origin.url"); got != url {
		t.Errorf("remote.origin.url = %q, want %q", got, url)
	}
	cfg := readFile(t, filepath.Join(mirror, "config"))
	if strings.Contains(cfg, wsToken) || strings.Contains(cfg, authHeader(wsToken)) || strings.Contains(strings.ToLower(cfg), "extraheader") {
		t.Errorf("mirror config carries the token:\n%s", cfg)
	}
}

func TestMirrorSyncRejectsCredentialURL(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(t.TempDir(), "mirrors")
	for _, u := range []string{"https://x-access-token:" + wsToken + "@github.com/o/r.git", "https://user@github.com/o/r.git"} {
		_, err := Mirror{Dir: dir}.Sync(context.Background(), mirrorTarget, u, "", f.Head)
		if err == nil {
			t.Errorf("Sync accepted %q", u)
		} else if strings.Contains(err.Error(), wsToken) {
			t.Errorf("err carries the token: %v", err)
		}
		if err := FetchBlobs(context.Background(), filepath.Join(t.TempDir(), "m.git"), u, "", []string{strings.Repeat("a", 40)}); err == nil {
			t.Errorf("FetchBlobs accepted %q", u)
		}
	}
	if exists(dir) {
		t.Errorf("mirror created for a URL with credentials")
	}
}

// A mirror the previous version made holds every blob. It keeps working:
// nothing is fetched and nothing in it is removed.
func TestPrepareFromOldFullMirror(t *testing.T) {
	f := newFixture(t)
	dir := t.TempDir()
	old := filepath.Join(dir, "o", "r.git")
	fixGit(t, dir, "init", "-q", "--bare", old)
	fixGit(t, old, "fetch", "-q", "--no-tags", f.Repo, f.Main2, f.Head)
	for _, sha := range []string{f.Main2, f.Head} {
		fixGit(t, old, "update-ref", "refs/pr-review/"+sha, sha)
	}
	packs, _ := filepath.Glob(filepath.Join(old, "objects", "pack", "*"))

	path, err := Mirror{Dir: dir}.Sync(context.Background(), mirrorTarget, filepath.Join(t.TempDir(), "gone.git"), "", f.Main2, f.Head)
	if err != nil || path != old {
		t.Fatalf("Sync of the old mirror = %q, %v", path, err)
	}
	in := fixtureInput(f, path)
	in.FetchBlobs = func(ctx context.Context, oids []string) error {
		return FetchBlobs(ctx, path, filepath.Join(t.TempDir(), "gone.git"), "", oids)
	}
	got, err := Prepare(context.Background(), filepath.Join(t.TempDir(), "ws"), in)
	if err != nil {
		t.Fatalf("Prepare from the old mirror: %v", err)
	}
	_, want := prepareFixture(t, f)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Prepared from the old mirror = %+v, want %+v", got, want)
	}
	for _, p := range packs {
		if !exists(p) {
			t.Errorf("%s removed", p)
		}
	}
}

func TestFetchCommandsHardened(t *testing.T) {
	sha := strings.Repeat("a", 40)
	sync, _ := syncFetchCommand("/m.git", wsToken, []string{sha})
	blobs, _ := blobFetchCommand("/m.git", wsToken)
	for name, args := range map[string][]string{"Sync": sync, "FetchBlobs": blobs} {
		for _, flag := range []string{"--recurse-submodules=no", "--no-write-fetch-head", "--filter=blob:none", "--no-tags"} {
			if !containsStr(args, flag) {
				t.Errorf("%s fetch argv lacks %s: %q", name, flag, args)
			}
		}
		if i := slices.Index(args, "fetch"); i < 0 || slices.Index(args, "--recurse-submodules=no") < i {
			t.Errorf("%s: flags must follow the fetch subcommand: %q", name, args)
		}
		if strings.Contains(strings.Join(args, " "), wsToken) {
			t.Errorf("%s argv carries the token", name)
		}
	}
	if sync[len(sync)-1] != sha || !containsStr(sync, mirrorRemote) {
		t.Errorf("Sync argv = %q, want the remote then the sha", sync)
	}
	if !containsStr(blobs, "--stdin") {
		t.Errorf("FetchBlobs argv = %q, want --stdin", blobs)
	}
	ls, env := lsRemoteCommand("https://github.com/o/r.git", wsToken)
	if want := []string{"ls-remote", "--symref", "--", "https://github.com/o/r.git", "HEAD"}; !slices.Equal(ls, want) {
		t.Errorf("ls-remote argv = %q, want %q", ls, want)
	}
	if !containsStr(env, "GIT_CONFIG_VALUE_0=AUTHORIZATION: basic "+authHeader(wsToken)) || !containsStr(env, "GIT_TERMINAL_PROMPT=0") {
		t.Errorf("ls-remote env lacks the auth header or the hardening: %q", env)
	}
}

func TestFetchTimeout(t *testing.T) {
	f := newFixture(t)
	old := fetchTimeout
	fetchTimeout = time.Nanosecond
	t.Cleanup(func() { fetchTimeout = old })

	m := Mirror{Dir: t.TempDir()}
	_, err := m.Sync(context.Background(), mirrorTarget, f.Repo, "", f.Main2, f.Head)
	if !errors.Is(err, ErrFetch) {
		t.Fatalf("Sync with a 1ns fetch deadline: err = %v, want ErrFetch", err)
	}

	fetchTimeout = old
	path, err := m.Sync(context.Background(), mirrorTarget, f.Repo, "", f.Main2, f.Head)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	fetchTimeout = time.Nanosecond
	err = FetchBlobs(context.Background(), path, f.Repo, "", []string{blobID(t, f, f.Head, "app/a.rb")})
	if !errors.Is(err, ErrFetch) {
		t.Errorf("FetchBlobs with a 1ns fetch deadline: err = %v, want ErrFetch", err)
	}
}

// groupGone waits up to 2 s for the process group pgid to have no member.
func groupGone(pgid int) bool {
	for range 40 {
		if err := syscall.Kill(-pgid, 0); errors.Is(err, syscall.ESRCH) {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// A network command whose child keeps the output pipe open is stopped at its
// deadline, and no process of its group survives: SIGTERM to the group, or
// SIGKILL once WaitDelay has passed when SIGTERM is ignored.
func TestRunNetStopsProcessGroup(t *testing.T) {
	old, oldHook := fetchTimeout, netStarted
	t.Cleanup(func() { fetchTimeout, netStarted = old, oldHook })
	fetchTimeout = 300 * time.Millisecond
	for name, script := range map[string]string{
		"term":        "sleep 60 & echo started; wait",
		"ignore term": `trap "" TERM; sleep 60 & echo started; wait`,
	} {
		t.Run(name, func(t *testing.T) {
			var pgid int
			netStarted = func(pid int) { pgid = pid }
			start := time.Now()
			_, err := runNet(context.Background(), "sh", fetchEnv(), nil, "-c", script)
			if took := time.Since(start); took > fetchTimeout+6*time.Second {
				t.Errorf("returned after %s, want at most the deadline + 6s", took)
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("err = %v, want the deadline", err)
			}
			if pgid == 0 || !groupGone(pgid) {
				t.Errorf("process group %d still has a live process", pgid)
			}
		})
	}
}

// gitShim puts first on PATH a git that hangs on fetch, as a fetch whose
// git-remote-https never answers does, and runs the real git otherwise.
func gitShim(t *testing.T) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not on PATH")
	}
	dir := t.TempDir()
	script := "#!/bin/sh\nfor a in \"$@\"; do if [ \"$a\" = fetch ]; then sleep 60 & wait; exit 1; fi; done\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestMirrorSyncHungFetchReleasesLock(t *testing.T) {
	f := newFixture(t)
	path0 := os.Getenv("PATH")
	old := fetchTimeout
	t.Cleanup(func() { fetchTimeout = old })
	fetchTimeout = 300 * time.Millisecond
	gitShim(t)
	m := Mirror{Dir: t.TempDir()}

	start := time.Now()
	_, err := m.Sync(context.Background(), mirrorTarget, f.Repo, wsToken, f.Head)
	if took := time.Since(start); took > fetchTimeout+6*time.Second {
		t.Errorf("Sync returned after %s", took)
	}
	if !errors.Is(err, ErrFetch) || strings.Contains(err.Error(), wsToken) {
		t.Fatalf("err = %v, want ErrFetch without the token", err)
	}
	if exists(filepath.Join(m.Dir, "o", "r.git.lock")) {
		t.Errorf("lock left after the fetch was stopped")
	}

	t.Setenv("PATH", path0)
	fetchTimeout = old
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := m.Sync(ctx, mirrorTarget, f.Repo, wsToken, f.Head); err != nil {
		t.Fatalf("next Sync: %v", err)
	}
}

// writeLock writes a lock file at p holding info, modified at mod.
func writeLock(t *testing.T, p string, info LockInfo, mod time.Time) {
	t.Helper()
	b, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mod, mod); err != nil {
		t.Fatal(err)
	}
}

// deadPID returns the pid of a process that has exited.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

func TestLockFileRecordsHolder(t *testing.T) {
	p := filepath.Join(t.TempDir(), "m.git.lock")
	before := time.Now().Add(-time.Second)
	unlock, err := lockFile(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	var info LockInfo
	if err := json.Unmarshal([]byte(readFile(t, p)), &info); err != nil {
		t.Fatalf("lock file is not LockInfo JSON: %v", err)
	}
	host, _ := os.Hostname()
	if info.PID != os.Getpid() || info.Host != host || info.Since.Before(before) || info.Since.After(time.Now()) {
		t.Errorf("LockInfo = %+v, want this process on %q", info, host)
	}
	if err := unlock(); err != nil || exists(p) {
		t.Errorf("unlock = %v, lock exists %v", err, exists(p))
	}
}

func TestLockFileHolders(t *testing.T) {
	host, _ := os.Hostname()
	now := time.Now()
	for _, c := range []struct {
		name  string
		info  LockInfo
		mod   time.Time
		taken bool
	}{
		{"dead pid on this host", LockInfo{PID: deadPID(t), Host: host, Since: now}, now, true},
		{"live pid on this host", LockInfo{PID: os.Getpid(), Host: host, Since: now}, now, false},
		{"other host", LockInfo{PID: deadPID(t), Host: "other-host", Since: now}, now, false},
		{"other host, 31 minutes old", LockInfo{PID: os.Getpid(), Host: "other-host", Since: now}, now.Add(-31 * time.Minute), true},
		{"live pid, not refreshed for 31 minutes", LockInfo{PID: os.Getpid(), Host: host, Since: now}, now.Add(-31 * time.Minute), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "m.git.lock")
			writeLock(t, p, c.info, c.mod)
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer cancel()
			start := time.Now()
			unlock, err := lockFile(ctx, p)
			if !c.taken {
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("err = %v, want to wait until the deadline", err)
				}
				var still LockInfo
				if json.Unmarshal([]byte(readFile(t, p)), &still) != nil || still.PID != c.info.PID {
					t.Errorf("the holder's lock file was replaced")
				}
				return
			}
			if err != nil {
				t.Fatalf("lock not taken: %v", err)
			}
			if took := time.Since(start); took > 300*time.Millisecond {
				t.Errorf("took %s to take a stale lock", took)
			}
			if err := unlock(); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestLockFileRefreshed(t *testing.T) {
	old := lockRefreshInterval
	lockRefreshInterval = 50 * time.Millisecond
	t.Cleanup(func() { lockRefreshInterval = old })
	if old > time.Minute {
		t.Errorf("lockRefreshInterval = %s, want at most a minute", old)
	}
	p := filepath.Join(t.TempDir(), "m.git.lock")
	unlock, err := lockFile(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(p, past, past); err != nil {
		t.Fatal(err)
	}
	refreshed := false
	for range 40 {
		time.Sleep(25 * time.Millisecond)
		if fi, err := os.Stat(p); err == nil && time.Since(fi.ModTime()) < time.Minute {
			refreshed = true
			break
		}
	}
	if !refreshed {
		t.Errorf("lock not refreshed while held")
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if exists(p) {
		t.Errorf("lock file back after unlock")
	}
}

func TestLockFileUnlockError(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "m.git.lock")
	unlock, err := lockFile(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	if err := unlock(); err == nil {
		t.Errorf("unlock hid the failure to remove the lock file")
	}
}

// packFiles returns the .pack files of the repository.
func packFiles(t *testing.T, repo string) []string {
	t.Helper()
	packs, err := filepath.Glob(filepath.Join(repo, "objects", "pack", "*.pack"))
	if err != nil {
		t.Fatal(err)
	}
	return packs
}

func TestMirrorRepack(t *testing.T) {
	f := newFixture(t)
	m := Mirror{Dir: t.TempDir()}
	path, err := m.Sync(context.Background(), mirrorTarget, f.Repo, "", f.Main2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Sync(context.Background(), mirrorTarget, f.Repo, "", f.Head); err != nil {
		t.Fatal(err)
	}
	fetched := []string{blobID(t, f, f.Head, "app/a.rb"), blobID(t, f, f.Base, "app/old.rb")}
	if err := FetchBlobs(context.Background(), path, f.Repo, "", fetched[:1]); err != nil {
		t.Fatal(err)
	}
	if err := FetchBlobs(context.Background(), path, f.Repo, "", fetched[1:]); err != nil {
		t.Fatal(err)
	}
	notFetched := blobID(t, f, f.Head, "app/new.rb")
	before := len(packFiles(t, path))
	// Any fetch would reach this remote, which is a valid repository.
	if err := setRemote(context.Background(), path, f.Repo); err != nil {
		t.Fatal(err)
	}

	if err := m.Repack(context.Background(), mirrorTarget); err != nil {
		t.Fatalf("Repack: %v", err)
	}
	if after := len(packFiles(t, path)); after > before {
		t.Errorf("%d pack files after Repack, %d before", after, before)
	}
	for _, sha := range []string{f.Main2, f.Head, f.Base} {
		if !hasCommit(t, path, sha) {
			t.Errorf("commit %s unreadable after Repack", sha)
		}
	}
	for _, sha := range []string{f.Main2, f.Head} {
		if got := fixGit(t, path, "rev-parse", "refs/pr-review/"+sha); got != sha {
			t.Errorf("refs/pr-review/%s = %q", sha, got)
		}
	}
	for _, id := range fetched {
		if !hasObject(t, path, id) {
			t.Errorf("fetched blob %s unreadable after Repack", id)
		}
	}
	if hasObject(t, path, notFetched) {
		t.Errorf("Repack fetched a blob: the mirror is no longer blob-less")
	}
	if exists(path + ".lock") {
		t.Errorf("lock left behind")
	}
	if err := (Mirror{Dir: t.TempDir()}).Repack(context.Background(), mirrorTarget); err == nil {
		t.Errorf("Repack of a missing mirror succeeded")
	}
}

func TestMirrorRemoveFetchLeftovers(t *testing.T) {
	f := newFixture(t)
	m := Mirror{Dir: t.TempDir()}
	path, err := m.Sync(context.Background(), mirrorTarget, f.Repo, "", f.Head)
	if err != nil {
		t.Fatal(err)
	}
	pack := filepath.Join(path, "objects", "pack")
	now := time.Now()
	old := now.Add(-7 * time.Hour)
	mk := func(name string, mod time.Time) string {
		p := filepath.Join(pack, name)
		writeFixtureFile(t, pack, name, "x")
		if err := os.Chtimes(p, mod, mod); err != nil {
			t.Fatal(err)
		}
		return p
	}
	gone := []string{
		mk("tmp_pack_aaaa", old),
		mk("tmp_idx_bbbb", old),
		mk("pack-1111.keep", old), // no pack
		mk("pack-2222.keep", old),
		mk("pack-2222.pack", old),
	}
	gone = gone[:4] // the old pack itself stays
	kept := []string{
		mk("tmp_pack_new", now),
		mk("pack-3333.keep", old), mk("pack-3333.pack", now), // its pack was written recently
		mk("pack-4444.keep", now),
		filepath.Join(pack, "pack-2222.pack"),
	}
	removed, err := m.RemoveFetchLeftovers(context.Background(), mirrorTarget, 6*time.Hour, now)
	if err != nil {
		t.Fatalf("RemoveFetchLeftovers: %v", err)
	}
	slices.Sort(removed)
	if want := slices.Sorted(slices.Values(gone)); !reflect.DeepEqual(removed, want) {
		t.Errorf("removed = %q, want %q", removed, want)
	}
	for _, p := range kept {
		if !exists(p) {
			t.Errorf("%s removed", p)
		}
	}
	if exists(path + ".lock") {
		t.Errorf("lock left behind")
	}
	if !hasCommit(t, path, f.Head) {
		t.Errorf("mirror damaged")
	}
	if _, err := m.RemoveFetchLeftovers(context.Background(), mirrorTarget, time.Minute, now); err == nil {
		t.Errorf("a threshold under %s accepted", MinSweepAge)
	}
}

// Several waiters racing for one stale lock: exactly one holds it at a time.
func TestLockFileStaleTakeoverRace(t *testing.T) {
	oldHook := lockJudgedHook
	t.Cleanup(func() { lockJudgedHook = oldHook })
	// Every waiter judges the lock stale before any of them takes it over.
	lockJudgedHook = func() { time.Sleep(30 * time.Millisecond) }
	for trial := range 5 {
		p := filepath.Join(t.TempDir(), "m.git.lock")
		writeLock(t, p, LockInfo{PID: os.Getpid(), Host: "other-host", Since: time.Now()}, time.Now().Add(-31*time.Minute))
		var holders, most atomic.Int32
		var wg sync.WaitGroup
		errs := make(chan error, 8)
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				unlock, err := lockFile(ctx, p)
				if err != nil {
					errs <- err
					return
				}
				n := holders.Add(1)
				for {
					m := most.Load()
					if n <= m || most.CompareAndSwap(m, n) {
						break
					}
				}
				time.Sleep(20 * time.Millisecond)
				holders.Add(-1)
				if err := unlock(); err != nil {
					errs <- err
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Errorf("trial %d: %v", trial, err)
		}
		if n := most.Load(); n != 1 {
			t.Fatalf("trial %d: %d waiters held the lock at once", trial, n)
		}
		if left, _ := filepath.Glob(p + "*"); len(left) != 0 {
			t.Errorf("trial %d: files left: %q", trial, left)
		}
	}
}

// A failure to remove the lock file is returned by the function that held it.
func TestUnlockErrorReturnedByCallers(t *testing.T) {
	f := newFixture(t)
	m := Mirror{Dir: t.TempDir()}
	path, err := m.Sync(context.Background(), mirrorTarget, f.Repo, "", f.Head)
	if err != nil {
		t.Fatal(err)
	}
	old := removeLockFile
	removeLockFile = func(p string) error {
		os.Remove(p)
		return errors.New("injected unlock failure")
	}
	t.Cleanup(func() { removeLockFile = old })
	check := func(name string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "injected unlock failure") {
			t.Errorf("%s: err = %v, want the unlock failure", name, err)
		}
	}
	_, err = m.Sync(context.Background(), mirrorTarget, f.Repo, "", f.Head)
	check("Sync", err)
	check("FetchBlobs", FetchBlobs(context.Background(), path, f.Repo, "", []string{blobID(t, f, f.Head, "app/a.rb")}))
	check("Repack", m.Repack(context.Background(), mirrorTarget))
	_, err = m.RemoveFetchLeftovers(context.Background(), mirrorTarget, 6*time.Hour, time.Now())
	check("RemoveFetchLeftovers", err)
}
