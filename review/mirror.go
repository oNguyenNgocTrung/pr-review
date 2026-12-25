package review

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// ErrFetch means objects under review could not be fetched into the mirror.
var ErrFetch = errors.New("review: fetch failed")

// Mirror keeps one bare repository per target repository under Dir, at
// <Dir>/<owner in lowercase>/<repo in lowercase>.git. It holds commits and
// trees, and only the blobs Prepare asked for (FetchBlobs). Sync and
// FetchBlobs are the only steps that use the GitHub token; Prepare reads the
// mirror without one.
type Mirror struct{ Dir string }

const (
	mirrorLockRetry = 200 * time.Millisecond
	mirrorLockWait  = 10 * time.Minute
	mirrorLockStale = 30 * time.Minute

	// mirrorRemote is the mirror's promisor remote, whose URL Sync and
	// FetchBlobs set to the remote they fetch from.
	mirrorRemote = "origin"
	// fetchBlobsBatch is the most ids one fetch asks for.
	fetchBlobsBatch = 5000
)

// Sync creates the mirror of t's repository if it does not exist, then
// fetches from remoteURL the commits and trees, not the blobs
// (--filter=blob:none), of each of shas it does not hold yet. Each sha gets
// the ref refs/pr-review/<sha>, so gc keeps it. It returns the mirror's path.
//
// A mirror an earlier version made with every blob keeps working: nothing in
// it is removed.
//
// One Sync or FetchBlobs at a time works on a mirror: the others wait on
// <path>.lock, up to 10 minutes or until ctx is done. remoteURL is written to
// the mirror's config and must not carry credentials. The token travels only
// in git's environment and never reaches git's argv, any file under Dir, or
// the returned error. The fetch never writes FETCH_HEAD, never recurses into
// submodules, and is stopped, with every process it started, after 10
// minutes (see netGit).
func (m Mirror) Sync(ctx context.Context, t Target, remoteURL, token string, shas ...string) (_ string, err error) {
	if len(shas) == 0 {
		return "", errors.New("review: mirror: no sha to fetch")
	}
	for _, sha := range shas {
		if !shaRe.MatchString(sha) {
			return "", errors.New("review: mirror: sha must be 40 lowercase hex characters")
		}
	}
	if err := checkRemoteURL(remoteURL); err != nil {
		return "", err
	}
	if err := checkGitVersion(ctx); err != nil {
		return "", err
	}
	path, err := m.path(t)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", fmt.Errorf("review: mirror: %w", err)
	}
	unlock, err := lockFile(ctx, path+".lock")
	if err != nil {
		return "", err
	}
	defer unlockInto(unlock, &err)

	// init on an existing repository only reinitialises it, so a mirror a
	// previous Sync left half made is completed here.
	if _, err := git(ctx, gitEnv(), "init", "-q", "--bare", "--", path); err != nil {
		return "", err
	}
	if _, err := git(ctx, gitEnv(), "-C", path, "config", "gc.auto", "0"); err != nil {
		return "", err
	}
	var missing []string
	for _, sha := range shas {
		if _, err := git(ctx, gitEnv(), "-C", path, "cat-file", "-e", sha+"^{commit}"); err != nil {
			missing = append(missing, sha)
		}
	}
	if len(missing) > 0 {
		if err := setRemote(ctx, path, remoteURL); err != nil {
			return "", err
		}
		args, env := syncFetchCommand(path, token, missing)
		if _, err := netGit(ctx, env, nil, args...); err != nil {
			return "", fmt.Errorf("%w: %s: %s", ErrFetch, strings.Join(missing, " "), redact(err.Error(), token))
		}
	}
	for _, sha := range shas {
		if _, err := git(ctx, gitEnv(), "-C", path, "update-ref", "refs/pr-review/"+sha, sha); err != nil {
			return "", err
		}
	}
	return path, nil
}

// ErrNoCommitBefore means the default branch has no commit at or before the
// date CommitAsOf was given.
var ErrNoCommitBefore = errors.New("review: mirror: no commit on the default branch before the date")

// DefaultBranchTip returns the tip of the default branch of t's repository,
// read from remoteURL with `git ls-remote --symref`, after fetching its
// commits and trees into the mirror (creating it if needed) when missing,
// blob-less and named refs/pr-review/<tip>. It takes the mirror's lock, keeps
// the token as Sync does (environment only, redacted from errors), and stops
// each network call after 10 minutes.
func (m Mirror) DefaultBranchTip(ctx context.Context, t Target, remoteURL, token string) (_ string, err error) {
	if err := checkRemoteURL(remoteURL); err != nil {
		return "", err
	}
	if err := checkGitVersion(ctx); err != nil {
		return "", err
	}
	path, err := m.path(t)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", fmt.Errorf("review: mirror: %w", err)
	}
	unlock, err := lockFile(ctx, path+".lock")
	if err != nil {
		return "", err
	}
	defer unlockInto(unlock, &err)
	if _, err := git(ctx, gitEnv(), "init", "-q", "--bare", "--", path); err != nil {
		return "", err
	}
	if _, err := git(ctx, gitEnv(), "-C", path, "config", "gc.auto", "0"); err != nil {
		return "", err
	}

	args, env := lsRemoteCommand(remoteURL, token)
	out, err := netGit(ctx, env, nil, args...)
	if err != nil {
		return "", fmt.Errorf("%w: default branch: %s", ErrFetch, redact(err.Error(), token))
	}
	tip, err := parseSymrefHEAD(string(out))
	if err != nil {
		return "", err
	}
	if _, err := git(ctx, gitEnv(), "-C", path, "cat-file", "-e", tip+"^{commit}"); err != nil {
		if err := setRemote(ctx, path, remoteURL); err != nil {
			return "", err
		}
		args, env := syncFetchCommand(path, token, []string{tip})
		if _, err := netGit(ctx, env, nil, args...); err != nil {
			return "", fmt.Errorf("%w: default branch tip %s: %s", ErrFetch, tip, redact(err.Error(), token))
		}
	}
	if _, err := git(ctx, gitEnv(), "-C", path, "update-ref", "refs/pr-review/"+tip, tip); err != nil {
		return "", err
	}
	return tip, nil
}

// OnDefaultBranch reports whether sha, a commit the mirror of t's repository
// holds (see Sync), is an ancestor of (or is) its default branch's tip (see
// DefaultBranchTip).
func (m Mirror) OnDefaultBranch(ctx context.Context, t Target, remoteURL, token, sha string) (bool, error) {
	if !shaRe.MatchString(sha) {
		return false, errors.New("review: mirror: sha must be 40 lowercase hex characters")
	}
	tip, err := m.DefaultBranchTip(ctx, t, remoteURL, token)
	if err != nil {
		return false, err
	}
	path, err := m.path(t)
	if err != nil {
		return false, err
	}
	err = gitTo(ctx, gitEnv(), nil, io.Discard, "-C", path, "merge-base", "--is-ancestor", sha, tip)
	var exit *exec.ExitError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return false, nil
	}
	return false, err
}

// CommitAsOf returns the last commit on the first-parent line of tip (a
// commit the mirror of t's repository holds, see DefaultBranchTip) whose
// committer date is at or before asOf, or ErrNoCommitBefore. It never
// fetches.
func (m Mirror) CommitAsOf(ctx context.Context, t Target, tip string, asOf time.Time) (string, error) {
	if !shaRe.MatchString(tip) {
		return "", errors.New("review: mirror: sha must be 40 lowercase hex characters")
	}
	path, err := m.path(t)
	if err != nil {
		return "", err
	}
	out, err := git(ctx, gitEnv(), "-C", path, "rev-list", "-1", "--first-parent",
		"--before="+asOf.UTC().Format(time.RFC3339), tip, "--")
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(string(out))
	if sha == "" {
		return "", ErrNoCommitBefore
	}
	if !shaRe.MatchString(sha) {
		return "", fmt.Errorf("review: mirror: unexpected rev-list output %q", sha)
	}
	return sha, nil
}

// lsRemoteCommand returns git's argv and environment for reading remoteURL's
// HEAD and the branch it points to. The token travels as in fetchCommand.
func lsRemoteCommand(remoteURL, token string) (args, env []string) {
	return []string{"ls-remote", "--symref", "--", remoteURL, "HEAD"}, authEnv(token)
}

var (
	symrefLineRe = regexp.MustCompile(`^ref: refs/heads/[^\t\n]+\tHEAD$`)
	headLineRe   = regexp.MustCompile(`^([0-9a-f]{40})\tHEAD$`)
)

// parseSymrefHEAD returns the tip of the default branch from the output of
// `git ls-remote --symref -- <url> HEAD`, which must be exactly the line
// "ref: refs/heads/<name>\tHEAD" then the line "<40 hex>\tHEAD".
func parseSymrefHEAD(out string) (string, error) {
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 2 || !symrefLineRe.MatchString(lines[0]) {
		return "", errors.New("review: mirror: unexpected ls-remote output for HEAD")
	}
	m := headLineRe.FindStringSubmatch(lines[1])
	if m == nil {
		return "", errors.New("review: mirror: unexpected ls-remote output for HEAD")
	}
	return m[1], nil
}

// FetchBlobs fetches from remoteURL into the mirror at mirrorPath each blob
// of oids it does not hold yet, at most 5,000 ids per fetch, passed on
// stdin. With no id it runs nothing; when every blob is there it does not
// reach the remote. It takes the mirror's lock like Sync, keeps the token as
// Sync does, and stops each fetch after 10 minutes.
func FetchBlobs(ctx context.Context, mirrorPath, remoteURL, token string, oids []string) (err error) {
	for _, id := range oids {
		if !shaRe.MatchString(id) {
			return errors.New("review: mirror: object id must be 40 lowercase hex characters")
		}
	}
	if len(oids) == 0 {
		return nil
	}
	if err := checkRemoteURL(remoteURL); err != nil {
		return err
	}
	oids = slices.Compact(slices.Sorted(slices.Values(oids)))
	missing, err := missingObjects(ctx, mirrorPath, oids)
	if err != nil || len(missing) == 0 {
		return err
	}
	unlock, err := lockFile(ctx, mirrorPath+".lock")
	if err != nil {
		return err
	}
	defer unlockInto(unlock, &err)
	// Another holder of the lock may have fetched some meanwhile.
	if missing, err = missingObjects(ctx, mirrorPath, missing); err != nil || len(missing) == 0 {
		return err
	}
	if err := setRemote(ctx, mirrorPath, remoteURL); err != nil {
		return err
	}
	for batch := range slices.Chunk(missing, fetchBlobsBatch) {
		args, env := blobFetchCommand(mirrorPath, token)
		stdin := strings.NewReader(strings.Join(batch, "\n") + "\n")
		if _, err := netGit(ctx, env, stdin, args...); err != nil {
			return fmt.Errorf("%w: %d blobs: %s", ErrFetch, len(batch), redact(err.Error(), token))
		}
	}
	return nil
}

// missingObjects returns the ids of oids the repository does not hold. It
// never fetches.
func missingObjects(ctx context.Context, repo string, oids []string) ([]string, error) {
	sizes, err := objectSizes(ctx, repo, oids)
	if err != nil {
		return nil, err
	}
	var missing []string
	for _, id := range oids {
		if _, ok := sizes[id]; !ok {
			missing = append(missing, id)
		}
	}
	return missing, nil
}

// checkRemoteURL refuses a URL with a user name or password in it: Sync and
// FetchBlobs write the URL to the mirror's config.
func checkRemoteURL(remoteURL string) error {
	if remoteURL == "" {
		return errors.New("review: mirror: no remote URL")
	}
	if strings.Contains(remoteURL, "://") {
		u, err := url.Parse(remoteURL)
		if err != nil || u.User != nil {
			return errors.New("review: mirror: the remote URL must not carry credentials")
		}
	}
	return nil
}

// setRemote points the mirror's promisor remote at remoteURL.
func setRemote(ctx context.Context, path, remoteURL string) error {
	_, err := git(ctx, gitEnv(), "-C", path, "config", "remote."+mirrorRemote+".url", remoteURL)
	return err
}

// Targets lists the repositories with a mirror under Dir, laid out as
// <Dir>/<owner>/<repo>.git, as Targets with only Owner and Repo set.
// Symlinks are skipped. A missing Dir holds none.
func (m Mirror) Targets() ([]Target, error) {
	owners, err := os.ReadDir(m.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("review: mirror: %w", err)
	}
	var out []Target
	for _, o := range owners {
		if !o.IsDir() {
			continue
		}
		repos, err := os.ReadDir(filepath.Join(m.Dir, o.Name()))
		if err != nil {
			return out, fmt.Errorf("review: mirror: %w", err)
		}
		for _, r := range repos {
			if name, ok := strings.CutSuffix(r.Name(), ".git"); ok && r.IsDir() && name != "" {
				out = append(out, Target{Owner: o.Name(), Repo: name})
			}
		}
	}
	return out, nil
}

// path returns the absolute path of t's mirror. It fails unless the path is
// exactly <Dir>/<owner>/<repo>.git, so no owner or repo name can leave Dir.
func (m Mirror) path(t Target) (string, error) {
	if m.Dir == "" {
		return "", errors.New("review: mirror: no directory")
	}
	dir, err := filepath.Abs(m.Dir)
	if err != nil {
		return "", fmt.Errorf("review: mirror: %w", err)
	}
	owner, repo := strings.ToLower(t.Owner), strings.ToLower(t.Repo)
	p := filepath.Join(dir, owner, repo+".git")
	parent := filepath.Dir(p)
	if owner == "" || repo == "" || filepath.Dir(parent) != dir ||
		filepath.Base(parent) != owner || filepath.Base(p) != repo+".git" {
		return "", fmt.Errorf("review: mirror: unsafe repository name %q/%q", t.Owner, t.Repo)
	}
	return p, nil
}

// LockInfo is what a mirror's lock file holds, as JSON: the process holding
// the lock, the host it runs on, and since when.
type LockInfo struct {
	PID   int
	Host  string
	Since time.Time
}

// lockRefreshInterval is how often a held lock file's modification time is
// refreshed, well inside mirrorLockStale.
var lockRefreshInterval = 30 * time.Second

// lockFile creates the lock file p holding this process's LockInfo, retrying
// every 200 ms while another holder has it, for up to 10 minutes or until ctx
// is done. A lock is taken as left behind, and taken over (see
// takeOverLock), when its holder is a process of this host that is no
// longer alive, or when it was not refreshed for 30 minutes (the only rule
// for a lock of another host). While held, its
// modification time is refreshed every lockRefreshInterval. The returned func
// stops the refresh and removes the lock; it reports a failure to remove it.
func lockFile(ctx context.Context, p string) (unlock func() error, err error) {
	host, _ := os.Hostname()
	deadline := time.Now().Add(mirrorLockWait)
	for {
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err == nil {
			info, _ := json.Marshal(LockInfo{PID: os.Getpid(), Host: host, Since: time.Now().UTC()})
			_, werr := f.Write(info)
			if cerr := f.Close(); werr == nil {
				werr = cerr
			}
			if werr != nil {
				os.Remove(p)
				return nil, fmt.Errorf("review: mirror: %w", werr)
			}
			return holdLock(p), nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("review: mirror: %w", err)
		}
		if judged, ok := lockLeftBehind(p, host); ok {
			if lockJudgedHook != nil {
				lockJudgedHook()
			}
			taken, err := takeOverLock(p, judged, host)
			if err != nil {
				return nil, err
			}
			if taken {
				continue
			}
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("review: mirror: %s still locked after %s", p, mirrorLockWait)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("review: mirror: waiting for %s: %w", p, ctx.Err())
		case <-time.After(mirrorLockRetry):
		}
	}
}

// removeLockFile removes a lock file; tests replace it.
var removeLockFile = os.Remove

// lockJudgedHook, when set, runs after a waiter judged a lock left behind
// and before it takes it over; tests use it.
var lockJudgedHook func()

// holdLock refreshes the lock file p's modification time until the returned
// func is called; that func then removes p, once.
func holdLock(p string) func() error {
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(lockRefreshInterval)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				now := time.Now()
				os.Chtimes(p, now, now)
			}
		}
	}()
	var once sync.Once
	var err error
	return func() error {
		once.Do(func() {
			close(stop)
			<-done
			if rerr := removeLockFile(p); rerr != nil {
				err = fmt.Errorf("review: mirror: unlock: %w", rerr)
			}
		})
		return err
	}
}

// lockLeftBehind reads the lock file p and reports whether it may be taken
// over (see lockStale), returning the content it judged.
func lockLeftBehind(p, host string) (judged []byte, ok bool) {
	fi, err := os.Lstat(p)
	if err != nil {
		return nil, false
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, false
	}
	return b, lockStale(fi.ModTime(), b, host)
}

// lockStale reports whether a lock file modified at mod and holding b was
// left behind: not refreshed for mirrorLockStale, or its LockInfo names a
// process of host that is not alive.
func lockStale(mod time.Time, b []byte, host string) bool {
	if time.Since(mod) > mirrorLockStale {
		return true
	}
	var info LockInfo
	if json.Unmarshal(b, &info) != nil {
		return false
	}
	return host != "" && info.Host == host && info.PID > 0 && !pidAlive(info.PID)
}

// takeoverSeq makes the names takeOverLock renames locks to unique.
var takeoverSeq atomic.Uint64

// takeOverLock removes the lock file p judged left behind with content
// judged, without ever removing a lock another waiter took meanwhile: it
// renames p to a unique name, and removes the renamed file only if it still
// holds judged and is still left behind. Otherwise the renamed file is
// another waiter's live lock: it is linked back to p (never over a lock
// that is there by then) and taken reports false.
func takeOverLock(p string, judged []byte, host string) (taken bool, err error) {
	tmp := fmt.Sprintf("%s.stale-%d-%d", p, os.Getpid(), takeoverSeq.Add(1))
	if err := os.Rename(p, tmp); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("review: mirror: take over stale lock: %w", err)
	}
	b, rerr := os.ReadFile(tmp)
	fi, serr := os.Lstat(tmp)
	if rerr == nil && serr == nil && bytes.Equal(b, judged) && lockStale(fi.ModTime(), b, host) {
		if err := os.Remove(tmp); err != nil {
			return false, fmt.Errorf("review: mirror: remove stale lock: %w", err)
		}
		return true, nil
	}
	lerr := os.Link(tmp, p)
	if err := os.Remove(tmp); err != nil {
		return false, fmt.Errorf("review: mirror: take over stale lock: %w", err)
	}
	if lerr != nil && !errors.Is(lerr, fs.ErrExist) {
		return false, fmt.Errorf("review: mirror: put back a live lock: %w", lerr)
	}
	return false, nil
}

// pidAlive reports whether a process with this pid exists on this host.
func pidAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// unlockInto calls unlock and adds its error, if any, to *err.
func unlockInto(unlock func() error, err *error) {
	if uerr := unlock(); uerr != nil {
		*err = errors.Join(*err, uerr)
	}
}

// Repack packs every object of the mirror of t's repository into one pack
// (git keeps the objects fetched from the promisor remote in a promisor pack
// of their own), keeping unreachable objects, so the many small packs each
// fetch leaves do not pile up. It holds the mirror's lock, never fetches
// (GIT_NO_LAZY_FETCH) and needs no token. The mirror must exist.
func (m Mirror) Repack(ctx context.Context, t Target) (err error) {
	path, err := m.path(t)
	if err != nil {
		return err
	}
	if fi, err := os.Lstat(path); err != nil || !fi.IsDir() {
		return fmt.Errorf("review: mirror: no mirror of %s/%s", t.Owner, t.Repo)
	}
	unlock, err := lockFile(ctx, path+".lock")
	if err != nil {
		return err
	}
	defer unlockInto(unlock, &err)
	_, err = git(ctx, gitEnv(), "-C", path, "repack", "-a", "-d", "-k", "-q")
	return err
}

// minGitMinor is the oldest git 2.x the mirror works with: --attr-source
// needs 2.40 and GIT_NO_LAZY_FETCH 2.45.
const minGitMinor = 45

var (
	gitVersionMu      sync.Mutex
	gitVersionChecked bool // gitVersionErr holds the answer
	gitVersionErr     error
	gitVersionRe      = regexp.MustCompile(`^git version (\d+)\.(\d+)`)
)

// checkGitVersion fails when the installed git is older than 2.45. It runs
// `git version` once per process, and again only when ctx ended it: the next
// Round of the process must not fail for that.
func checkGitVersion(ctx context.Context) error {
	gitVersionMu.Lock()
	defer gitVersionMu.Unlock()
	if gitVersionChecked {
		return gitVersionErr
	}
	out, err := git(ctx, gitEnv(), "version")
	if err != nil && ctx.Err() != nil {
		return err
	}
	if err == nil {
		err = checkGitVersionString(string(out))
	}
	gitVersionChecked, gitVersionErr = true, err
	return err
}

// checkGitVersionString checks the output of `git version`.
func checkGitVersionString(s string) error {
	major, minor, err := parseGitVersion(s)
	if err != nil {
		return err
	}
	if major < 2 || (major == 2 && minor < minGitMinor) {
		return fmt.Errorf("review: git %d.%d is too old: PR Review needs git 2.%d or later", major, minor, minGitMinor)
	}
	return nil
}

// parseGitVersion returns the major and minor numbers of `git version` output.
func parseGitVersion(s string) (major, minor int, err error) {
	m := gitVersionRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, 0, fmt.Errorf("review: cannot read the git version from %q", s)
	}
	major, _ = strconv.Atoi(m[1])
	minor, _ = strconv.Atoi(m[2])
	return major, minor, nil
}

// fetchEnv is the environment of a fetch: no prompts, no user or system
// configuration. Unlike gitEnv it allows lazy fetching, which a fetch into a
// blob-less mirror may need.
func fetchEnv() []string {
	return []string{
		"PATH=" + os.Getenv("PATH"),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_SYSTEM=/dev/null",
	}
}

// gitEnv is the environment of every git command that is not a fetch:
// fetchEnv, and GIT_NO_LAZY_FETCH=1 so a missing blob is an error instead of
// a fetch over the network.
func gitEnv() []string {
	return append(fetchEnv(), "GIT_NO_LAZY_FETCH=1")
}

// authHeader returns the base64 credential carried in the fetch's auth header.
func authHeader(token string) string {
	return base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
}

// fetchCommand returns git's argv and environment for `git fetch -q
// --no-tags <fetchArgs>` in the repository dir. The token travels only in
// the environment, as http.extraheader.
func fetchCommand(dir, token string, fetchArgs ...string) (args, env []string) {
	args = append([]string{"-C", dir, "fetch", "-q", "--no-tags"}, fetchArgs...)
	return args, authEnv(token)
}

// authEnv is fetchEnv with the token, if any, as http.extraheader.
func authEnv(token string) []string {
	env := fetchEnv()
	if token != "" {
		env = append(env,
			"GIT_CONFIG_COUNT=1",
			"GIT_CONFIG_KEY_0=http.extraheader",
			"GIT_CONFIG_VALUE_0=AUTHORIZATION: basic "+authHeader(token),
		)
	}
	return env
}

// fetchTimeout bounds one git command that reaches the network (see netGit).
var fetchTimeout = 10 * time.Minute

// netWaitDelay is how long a network command stopped at its deadline (or on
// ctx) has to exit after SIGTERM, before its process group gets SIGKILL.
const netWaitDelay = 5 * time.Second

// netStarted, when set, is called with the pid (and process group id) of
// each network command once started; tests use it.
var netStarted func(pid int)

// netGit runs a git command that reaches the network (fetch, ls-remote) and
// returns its stdout; see runNet.
func netGit(ctx context.Context, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	return runNet(ctx, "git", env, stdin, args...)
}

// runNet runs bin with args and env in a process group of its own, stopped
// after fetchTimeout or when ctx is done: SIGTERM to the whole group, then,
// after netWaitDelay, SIGKILL. Once bin has exited the group gets SIGKILL
// anyway, so no helper it started (git-remote-https) outlives it or keeps its
// output open. The error carries bin's stderr; on a deadline or cancellation
// it wraps ctx's error.
func runNet(ctx context.Context, bin string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, &stdout, &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = netWaitDelay
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("review: workspace: %s: %w", gitName(args), err)
	}
	pid := cmd.Process.Pid
	if netStarted != nil {
		netStarted(pid)
	}
	err := cmd.Wait()
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			err = cerr
		}
		return nil, fmt.Errorf("review: workspace: %s: %w: %s", gitName(args), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

// syncFetchCommand is Sync's fetch of the commits and trees of missing.
// Nothing reads FETCH_HEAD (Sync names each sha with update-ref), and the
// commits' .gitmodules must not make git fetch anything else.
func syncFetchCommand(path, token string, missing []string) (args, env []string) {
	return fetchCommand(path, token, append([]string{"--no-write-fetch-head", "--recurse-submodules=no",
		"--filter=blob:none", mirrorRemote}, missing...)...)
}

// blobFetchCommand is FetchBlobs' fetch of the ids it writes to stdin.
func blobFetchCommand(path, token string) (args, env []string) {
	args, env = fetchCommand(path, token, "--no-write-fetch-head", "--recurse-submodules=no",
		"--filter=blob:none", "--stdin", mirrorRemote)
	// As git's own lazy fetch: send no "have" lines.
	return append([]string{"-c", "fetch.negotiationAlgorithm=noop"}, args...), env
}

// redact removes the token and its base64 credential from s.
func redact(s, token string) string {
	if token == "" {
		return s
	}
	s = strings.ReplaceAll(s, authHeader(token), "[REDACTED]")
	return strings.ReplaceAll(s, token, "[REDACTED]")
}

// RemoveFetchLeftovers removes, under the mirror's lock, what fetches killed
// before they could clean up left in the mirror of t's repository, when it
// was last modified before now - olderThan (at least MinSweepAge): the
// regular files objects/pack/tmp_pack_* and tmp_idx_*, and each
// objects/pack/pack-*.keep whose pack is missing or older too (repack never
// folds a kept pack). A .keep whose pack was written recently is never
// touched. It returns the paths removed.
func (m Mirror) RemoveFetchLeftovers(ctx context.Context, t Target, olderThan time.Duration, now time.Time) (removed []string, err error) {
	if olderThan < MinSweepAge {
		return nil, fmt.Errorf("review: mirror: age %s is under %s", olderThan, MinSweepAge)
	}
	path, err := m.path(t)
	if err != nil {
		return nil, err
	}
	if fi, err := os.Lstat(path); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("review: mirror: no mirror of %s/%s", t.Owner, t.Repo)
	}
	unlock, err := lockFile(ctx, path+".lock")
	if err != nil {
		return nil, err
	}
	defer unlockInto(unlock, &err)
	dir := filepath.Join(path, "objects", "pack")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("review: mirror: %w", err)
	}
	cutoff := now.Add(-olderThan)
	// old reports whether name is a regular file modified before cutoff;
	// found is false when it does not exist.
	old := func(name string) (isOld, found bool, err error) {
		fi, err := os.Lstat(filepath.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			return false, false, nil
		}
		if err != nil {
			return false, false, err
		}
		return fi.Mode().IsRegular() && fi.ModTime().Before(cutoff), true, nil
	}
	var errs []error
	for _, e := range entries {
		name := e.Name()
		tmp := strings.HasPrefix(name, "tmp_pack_") || strings.HasPrefix(name, "tmp_idx_")
		keep := strings.HasPrefix(name, "pack-") && strings.HasSuffix(name, ".keep")
		if !tmp && !keep {
			continue
		}
		isOld, _, err := old(name)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !isOld {
			continue
		}
		if keep {
			packOld, found, err := old(strings.TrimSuffix(name, ".keep") + ".pack")
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if found && !packOld {
				continue
			}
		}
		p := filepath.Join(dir, name)
		if err := os.Remove(p); err != nil {
			errs = append(errs, err)
			continue
		}
		removed = append(removed, p)
	}
	if len(errs) > 0 {
		return removed, fmt.Errorf("review: mirror: %w", errors.Join(errs...))
	}
	return removed, nil
}
