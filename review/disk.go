package review

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
	"time"
)

// maxContextBytes is the most bytes of one context file copied out of a
// Workspace.
const maxContextBytes = 5 << 20

// keyPattern matches a Target.Key.
const keyPattern = `[a-z0-9][a-z0-9-]{0,38}__[a-z0-9._-]{1,100}-[1-9][0-9]{0,6}-[0-9a-f]{12}-r[1-9][0-9]*`

var (
	// workspaceNameRe is the name Replay gives a Workspace: a Target.Key,
	// then "-" and the Unix time in nanoseconds it was made at.
	workspaceNameRe = regexp.MustCompile(`^` + keyPattern + `-[0-9]{19,}$`)
	// reviewTempRe is the name of a temporary file writeFileAtomic writes a
	// Review file through.
	reviewTempRe = regexp.MustCompile(`^\.` + keyPattern + `\.(?:md|json)\.[0-9]+\.tmp$`)
)

// MinSweepAge is the smallest age SweepWorkspaces, SweepTempFiles and
// Mirror.RemoveFetchLeftovers accept. It is above HuntTimeout, the longest a
// running Round goes without touchWorkspace, so its Workspace is never taken.
const MinSweepAge = time.Hour

// touchWorkspace marks the Workspace ws as in use now, for SweepWorkspaces.
// Best effort: when it fails, what is about to use ws finds out why.
func touchWorkspace(ws string) {
	now := time.Now()
	_ = os.Chtimes(ws, now, now)
}

// freeBytes returns the bytes an unprivileged process may still write on the
// file system holding dir, which must exist.
func freeBytes(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}

// RoundReserveBytes is the free space each running Round holds on top of
// ReplayConfig.MinFreeBytes, from its free space check until its Workspace
// is removed (see reserveSpace).
const RoundReserveBytes = 512 << 20

// freeSpace reads a file system's free bytes; tests replace it.
var freeSpace = freeBytes

// reserved is the free space held by the Rounds of this process that are
// running.
var reserved struct {
	sync.Mutex
	n uint64
}

// reservedBytes returns the free space the running Rounds hold.
func reservedBytes() uint64 {
	reserved.Lock()
	defer reserved.Unlock()
	return reserved.n
}

// reserveSpace checks that the file system of each of dirs has minFree
// bytes free plus RoundReserveBytes for each running Round, this one
// included (see checkFreeSpace), and if so holds RoundReserveBytes for this
// Round until release is called; release may be called more than once. The
// reservation is only known to this process: Rounds of another process on
// the same file system are not counted.
func reserveSpace(minFree uint64, dirs ...string) (release func(), err error) {
	reserved.Lock()
	defer reserved.Unlock()
	if err := checkRoundSpace(minFree, dirs...); err != nil {
		return nil, err
	}
	reserved.n += RoundReserveBytes
	var once sync.Once
	return func() {
		once.Do(func() {
			reserved.Lock()
			reserved.n -= RoundReserveBytes
			reserved.Unlock()
		})
	}, nil
}

// CheckRoundSpace returns ErrLowDisk when Replay with minFree as its
// MinFreeBytes would refuse to start a Round now, given its WorkDir and
// MirrorDir as dirs. It holds no space and makes no directory.
func CheckRoundSpace(minFree uint64, dirs ...string) error {
	reserved.Lock()
	defer reserved.Unlock()
	return checkRoundSpace(minFree, dirs...)
}

// checkRoundSpace is the check of reserveSpace, for a caller that holds the
// lock of reserved.
func checkRoundSpace(minFree uint64, dirs ...string) error {
	return checkFreeSpace(minFree+reserved.n+RoundReserveBytes, dirs...)
}

// checkFreeSpace returns ErrLowDisk, naming the directory and its free bytes,
// unless the file system of each of dirs has at least minFree bytes free. A
// directory not made yet is checked at its nearest existing parent.
func checkFreeSpace(minFree uint64, dirs ...string) error {
	for _, dir := range dirs {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return fmt.Errorf("review: replay: %w", err)
		}
		at := abs
		for {
			if _, err := os.Stat(at); err == nil || filepath.Dir(at) == at {
				break
			}
			at = filepath.Dir(at)
		}
		free, err := freeSpace(at)
		if err != nil {
			return fmt.Errorf("review: replay: free space of %s: %w", abs, err)
		}
		if free < minFree {
			return fmt.Errorf("%w: %s has %d bytes free, %d needed", ErrLowDisk, abs, free, minFree)
		}
	}
	return nil
}

// finishWorkspace copies the context files of the Workspace ws to ctxOut,
// then removes ws unless cfg.KeepWorkspace. kept reports whether ws is still
// there, saved whether ctxOut now holds at least one file. When the copy
// fails ws is kept.
func finishWorkspace(cfg ReplayConfig, ws, ctxOut string) (kept, saved bool, err error) {
	if _, err := os.Lstat(ws); errors.Is(err, fs.ErrNotExist) {
		return false, false, nil
	}
	n, err := copyContext(ws, ctxOut)
	if err != nil {
		return true, false, fmt.Errorf("review: replay: copy context: %w (workspace %s kept)", err, ws)
	}
	if cfg.KeepWorkspace {
		return true, n > 0, nil
	}
	if err := removeWorkspace(cfg.WorkDir, ws); err != nil {
		return true, n > 0, err
	}
	return false, n > 0, nil
}

// copyContext replaces the directory out with a copy of pr.json, diff.patch,
// prior.json, prior/ and candidates/ from ws's ContextDir, each file cut to maxContextBytes with
// a last line saying so. A file not there is skipped. It returns how many
// files it copied; with none, out does not exist afterwards. Anything but a
// directory at out is an error, and is left alone.
func copyContext(ws, out string) (n int, err error) {
	if fi, err := os.Lstat(out); err == nil && !fi.IsDir() {
		return 0, fmt.Errorf("%s is not a directory", out)
	}
	if err := os.RemoveAll(out); err != nil {
		return 0, err
	}
	defer func() {
		if err == nil && n == 0 {
			err = os.RemoveAll(out)
		}
	}()
	src := filepath.Join(ws, ContextDir)
	copyOne := func(rel string) error {
		ok, err := copyCapped(filepath.Join(src, rel), filepath.Join(out, rel))
		if ok {
			n++
		}
		return err
	}
	for _, name := range []string{"pr.json", "diff.patch"} {
		if err := copyOne(name); err != nil {
			return n, err
		}
	}
	if err := copyOne("prior.json"); err != nil {
		return n, err
	}
	for _, dir := range []string{"prior", "candidates"} {
		entries, err := os.ReadDir(filepath.Join(src, dir))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return n, err
		}
		for _, e := range entries {
			if e.Type().IsRegular() {
				if err := copyOne(filepath.Join(dir, e.Name())); err != nil {
					return n, err
				}
			}
		}
	}
	return n, nil
}

// copyCapped copies the regular file src to dst (parents made as needed), at
// most maxContextBytes of it, then a line saying it was truncated. A missing
// src is skipped; copied reports whether dst was written.
func copyCapped(src, dst string) (copied bool, err error) {
	in, err := os.Open(src)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return false, err
	}
	if !fi.Mode().IsRegular() {
		return false, fmt.Errorf("%s is not a regular file", src)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return false, err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return false, err
	}
	_, err = io.CopyN(out, in, maxContextBytes)
	if errors.Is(err, io.EOF) {
		err = nil
	}
	if err == nil && fi.Size() > maxContextBytes {
		_, err = fmt.Fprintf(out, "\n[%s is %d bytes; the first %d were kept, the rest truncated]\n",
			filepath.Base(src), fi.Size(), maxContextBytes)
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return true, err
}

// SweepWorkspaces removes the Workspaces a Round left under workDir (when
// its process died before removing them): the directories right under
// workDir whose name has the shape Replay gives a Workspace (a Target.Key,
// "-", 19 digits or more) and whose modification time is before
// now - olderThan. Nothing else is touched: no other name, no regular file,
// no symlink (never followed), never workDir itself. olderThan must be at
// least MinSweepAge: a running Round touches its Workspace before each Claude
// call and each load of a companion or submodule (see touchWorkspace), so its
// Workspace is never taken. It returns the paths removed; a missing workDir is
// not an error.
func SweepWorkspaces(workDir string, olderThan time.Duration, now time.Time) (removed []string, err error) {
	if olderThan < MinSweepAge {
		return nil, fmt.Errorf("review: sweep: age %s is under %s", olderThan, MinSweepAge)
	}
	abs, err := filepath.Abs(workDir)
	if err != nil {
		return nil, fmt.Errorf("review: sweep: %w", err)
	}
	entries, err := os.ReadDir(abs)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("review: sweep: %w", err)
	}
	cutoff := now.Add(-olderThan)
	var errs []error
	for _, e := range entries {
		if !workspaceNameRe.MatchString(e.Name()) {
			continue
		}
		p := filepath.Join(abs, e.Name())
		fi, err := os.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("review: sweep: %w", err))
			continue
		}
		if !fi.IsDir() || !fi.ModTime().Before(cutoff) {
			continue
		}
		if err := removeWorkspace(abs, p); err != nil {
			errs = append(errs, err)
			continue
		}
		removed = append(removed, p)
	}
	return removed, errors.Join(errs...)
}

// SweepTempFiles removes the temporary files a crash left while a Review
// file was being written (see writeFileAtomic): the regular files right
// under outDir named ".<key>.md.<n>.tmp" or ".<key>.json.<n>.tmp", key
// having the shape of a Target.Key, last modified before now - olderThan
// (at least MinSweepAge). Symlinks are never followed. It returns the paths
// removed; a missing outDir is not an error.
func SweepTempFiles(outDir string, olderThan time.Duration, now time.Time) (removed []string, err error) {
	if olderThan < MinSweepAge {
		return nil, fmt.Errorf("review: sweep: age %s is under %s", olderThan, MinSweepAge)
	}
	abs, err := filepath.Abs(outDir)
	if err != nil {
		return nil, fmt.Errorf("review: sweep: %w", err)
	}
	entries, err := os.ReadDir(abs)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("review: sweep: %w", err)
	}
	cutoff := now.Add(-olderThan)
	var errs []error
	for _, e := range entries {
		if !reviewTempRe.MatchString(e.Name()) {
			continue
		}
		p := filepath.Join(abs, e.Name())
		fi, err := os.Lstat(p)
		if err != nil || !fi.Mode().IsRegular() || !fi.ModTime().Before(cutoff) {
			continue
		}
		if err := os.Remove(p); err != nil {
			errs = append(errs, fmt.Errorf("review: sweep: %w", err))
			continue
		}
		removed = append(removed, p)
	}
	return removed, errors.Join(errs...)
}

// removeAll removes a Workspace; tests replace it.
var removeAll = os.RemoveAll

// removeWorkspace removes the Workspace ws, which must be a directory right
// under workDir (not workDir itself).
func removeWorkspace(workDir, ws string) error {
	absWork, err := filepath.Abs(workDir)
	if err != nil {
		return fmt.Errorf("review: replay: %w", err)
	}
	absWS, err := filepath.Abs(ws)
	if err != nil {
		return fmt.Errorf("review: replay: %w", err)
	}
	if filepath.Dir(absWS) != absWork || absWS == absWork {
		return fmt.Errorf("review: replay: refusing to remove %s: not a Workspace under %s", ws, workDir)
	}
	if err := removeAll(absWS); err != nil {
		return fmt.Errorf("review: replay: remove workspace: %w", err)
	}
	return nil
}
