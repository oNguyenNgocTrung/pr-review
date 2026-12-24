package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/oNguyenNgocTrung/pr-review/review"
)

// gap is something a Round cannot start without. run ends with it as an error;
// doctor prints it with the fix for the operating system.
type gap struct {
	what string
	hint string // the fix in words that hold on every system
	need need   // which commands doctor gives instead of hint, if any
}

// Error puts a semicolon before a hint about a variable to set, and a colon
// before one about something to install.
func (g *gap) Error() string {
	if strings.HasPrefix(g.hint, "set ") {
		return g.what + "; " + g.hint
	}
	return g.what + ": " + g.hint
}

// need is what a gap asks the user to install, update or log in to.
type need int

const (
	needHint need = iota // no command: the gap's hint says it all
	needGit
	needClaude
	needClaudeUpdate
	needClaudeLogin
	needGH
	needGHUpdate
	needGHLogin
)

// client is the GitHub API client of the token's user (see githubToken).
func client(ctx context.Context) (review.Client, error) {
	token, _, err := githubToken(ctx)
	if err != nil {
		return review.Client{}, err
	}
	return review.Client{Token: token, BaseURL: githubAPI}, nil
}

// Where githubToken finds the token.
const (
	fromGHToken     = "GH_TOKEN"
	fromGitHubToken = "GITHUB_TOKEN (read by gh)"
	fromGHLogin     = "the gh login"
)

// githubToken is GH_TOKEN, or without one the token gh gives: GITHUB_TOKEN when
// it is set, else that of its login. source says which.
func githubToken(ctx context.Context) (token, source string, err error) {
	if v := env("GH_TOKEN", ""); v != "" {
		return v, fromGHToken, nil
	}
	// Another host's token must not be sent to github.com.
	cmd := exec.CommandContext(ctx, "gh", "auth", "token", "--hostname", "github.com")
	// gh would answer with a GH_TOKEN of blanks.
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GH_TOKEN=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.WaitDelay = time.Second // what gh started may hold its output open
	out, err := cmd.Output()
	if errors.Is(err, exec.ErrWaitDelay) { // gh itself ended well
		err = nil
	}
	if token := strings.TrimSpace(string(out)); err == nil && token != "" {
		if token == env("GITHUB_TOKEN", "") {
			return token, fromGitHubToken, nil
		}
		return token, fromGHLogin, nil
	}
	if ctx.Err() != nil {
		return "", "", ctx.Err()
	}
	why, need := "gh auth token gave none", needGHLogin
	var exit *exec.ExitError
	if errors.Is(err, exec.ErrNotFound) {
		why, need = "gh is not installed", needGH
	} else if errors.As(err, &exit) && strings.Contains(string(exit.Stderr), "unknown ") {
		// gh before 2.17 has no gh auth token: an unknown command or flag.
		why, need = "gh is too old (it has no gh auth token)", needGHUpdate
	}
	return "", "", &gap{what: "no GitHub token: GH_TOKEN is not set and " + why, need: need,
		hint: "set GH_TOKEN, or install the GitHub CLI (https://cli.github.com) and run gh auth login"}
}

// storage is where run and maintain keep their files.
type storage struct{ out, work, mirror string }

// storageFlags adds -out, -work and -mirror to fs.
func storageFlags(fs *flag.FlagSet) *storage {
	s := &storage{}
	fs.StringVar(&s.out, "out", "", "`<folder>` for Reviews and other results (default ~/.pr-review/out)")
	fs.StringVar(&s.work, "work", "", "`<folder>` for Workspaces (default ~/.pr-review/work)")
	fs.StringVar(&s.mirror, "mirror", "", "`<folder>` for the mirrors of repositories (default ~/.pr-review/mirrors)")
	return s
}

// fillDefaults puts each part no flag placed under ~/.pr-review, making that
// folder for the user alone: what it holds includes private source.
func (s *storage) fillDefaults() error {
	root, err := s.placeDefaults()
	if err != nil || root == "" {
		return err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return fmt.Errorf("cannot make the folder to keep files in: %w", err)
	}
	return nil
}

// placeDefaults is fillDefaults without making the folder. root is that
// folder, "" when flags placed every part.
func (s *storage) placeDefaults() (root string, err error) {
	if s.out != "" && s.work != "" && s.mirror != "" {
		return "", nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", &gap{what: fmt.Sprintf("no home directory to keep files in (%v)", err),
			hint: "set HOME, or all of -out, -work and -mirror"}
	}
	root = filepath.Join(home, ".pr-review")
	for part, name := range map[*string]string{&s.out: "out", &s.work: "work", &s.mirror: "mirrors"} {
		if *part == "" {
			*part = filepath.Join(root, name)
		}
	}
	return root, nil
}

// checkWritable fails when run could not keep its files in s: a part, or the
// nearest folder above it when it is not made yet, is no folder the user may
// write to. It makes nothing. The parts must be placed.
func (s *storage) checkWritable() error {
	for _, part := range []string{s.out, s.work, s.mirror} {
		at := part
		for {
			// Lstat: a link to nowhere is in the way too.
			if _, err := os.Lstat(at); err == nil || filepath.Dir(at) == at {
				break
			}
			at = filepath.Dir(at)
		}
		const writeAndSearch = 0x2 | 0x1
		fi, err := os.Stat(at)
		if err == nil && fi.IsDir() && syscall.Access(at, writeAndSearch) == nil {
			continue
		}
		g := &gap{what: fmt.Sprintf("cannot keep files in %s: %s is not a folder you can write to", part, at),
			hint: "make " + at + " a folder that belongs to you, or set HOME to one"}
		if err != nil || !fi.IsDir() {
			g.hint = "move " + at + " away: a file or a broken link is in the place of a folder"
		}
		return g
	}
	return nil
}

// findClaude is the absolute path of the claude binary: bin, the value of
// CLAUDE_BIN, or claude on PATH when it is "". Absolute, since Claude runs in the Workspace.
func findClaude(bin string) (string, error) {
	name := claudeCommand(bin)
	path, err := exec.LookPath(name)
	if err == nil {
		path, err = filepath.Abs(path)
	}
	if err != nil {
		g := &gap{what: fmt.Sprintf("cannot run %q (%v)", name, err), need: needClaude,
			hint: "install Claude Code (https://claude.com/claude-code), or set CLAUDE_BIN to its path"}
		if bin != "" { // installing would not help
			g.need = needHint
		}
		return "", g
	}
	return path, nil
}

// claudeCommand is what the user types to run the Claude Code of CLAUDE_BIN.
func claudeCommand(bin string) string {
	if bin == "" {
		return "claude"
	}
	return bin
}

var gitVersionRe = regexp.MustCompile(`^git version (\d+)\.(\d+)`)

// checkGit returns the version of git, and fails unless it is 2.45 or later,
// which review.Mirror needs. The review package checks it too, but only after
// its first request to GitHub.
func checkGit(ctx context.Context) (version string, err error) {
	lacks := func(format string, args ...any) (string, error) {
		return "", &gap{what: fmt.Sprintf(format, args...), need: needGit,
			hint: "install git 2.45 or later (https://git-scm.com/downloads)"}
	}
	b, err := exec.CommandContext(ctx, "git", "version").Output()
	if errors.Is(err, exec.ErrNotFound) {
		return lacks("git is not installed")
	}
	if err != nil {
		return lacks("git version failed (%v)", err)
	}
	out := strings.TrimSpace(string(b))
	m := gitVersionRe.FindStringSubmatch(out)
	if m == nil {
		return lacks("git version printed %q", out)
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	if major < 2 || (major == 2 && minor < 45) {
		return lacks("git %d.%d is too old", major, minor)
	}
	return fmt.Sprintf("%d.%d", major, minor), nil
}
