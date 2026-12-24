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

	"github.com/oNguyenNgocTrung/pr-review/review"
)

// client is the GitHub API client of the token's user (see githubToken).
func client(ctx context.Context) (review.Client, error) {
	token, err := githubToken(ctx)
	if err != nil {
		return review.Client{}, err
	}
	return review.Client{Token: token, BaseURL: githubAPI}, nil
}

// githubToken is GH_TOKEN, or without one the token of the gh login.
func githubToken(ctx context.Context) (string, error) {
	if v := env("GH_TOKEN", ""); v != "" {
		return v, nil
	}
	// Another host's token must not be sent to github.com.
	cmd := exec.CommandContext(ctx, "gh", "auth", "token", "--hostname", "github.com")
	// gh would answer with a GH_TOKEN of blanks.
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GH_TOKEN=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	out, err := cmd.Output()
	if token := strings.TrimSpace(string(out)); err == nil && token != "" {
		return token, nil
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	why := "gh auth token gave none"
	if errors.Is(err, exec.ErrNotFound) {
		why = "gh is not installed"
	}
	return "", errors.New("no GitHub token: GH_TOKEN is not set and " + why +
		"; set GH_TOKEN, or install the GitHub CLI (https://cli.github.com) and run gh auth login")
}

// storage is where run and maintain keep their files.
type storage struct{ out, work, mirror string }

// storageFlags adds -out, -work and -mirror to fs.
func storageFlags(fs *flag.FlagSet) *storage {
	s := &storage{}
	fs.StringVar(&s.out, "out", "", "output directory (default ~/.pr-review/out)")
	fs.StringVar(&s.work, "work", "", "work directory for Workspaces (default ~/.pr-review/work)")
	fs.StringVar(&s.mirror, "mirror", "", "directory of the repositories' bare mirrors (default ~/.pr-review/mirrors)")
	return s
}

// fillDefaults puts each part no flag placed under ~/.pr-review, making that
// folder for the user alone: what it holds includes private source.
func (s *storage) fillDefaults() error {
	if s.out != "" && s.work != "" && s.mirror != "" {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("no home directory to keep files in (%w); set HOME, or all of -out, -work and -mirror", err)
	}
	root := filepath.Join(home, ".pr-review")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return fmt.Errorf("cannot make the folder to keep files in: %w", err)
	}
	for part, name := range map[*string]string{&s.out: "out", &s.work: "work", &s.mirror: "mirrors"} {
		if *part == "" {
			*part = filepath.Join(root, name)
		}
	}
	return nil
}

// findClaude is the absolute path of the claude binary: CLAUDE_BIN, or claude
// on PATH. Absolute, since Claude runs in the Workspace.
func findClaude() (string, error) {
	name := env("CLAUDE_BIN", "claude")
	bin, err := exec.LookPath(name)
	if err == nil {
		bin, err = filepath.Abs(bin)
	}
	if err != nil {
		return "", fmt.Errorf("cannot run %q (%w): install Claude Code (https://claude.com/claude-code), or set CLAUDE_BIN to its path", name, err)
	}
	return bin, nil
}

var gitVersionRe = regexp.MustCompile(`^git version (\d+)\.(\d+)`)

// checkGit fails unless git is 2.45 or later, which review.Mirror needs. The
// review package checks it too, but only after its first request to GitHub.
func checkGit(ctx context.Context) error {
	const install = "install git 2.45 or later (https://git-scm.com/downloads)"
	b, err := exec.CommandContext(ctx, "git", "version").Output()
	if errors.Is(err, exec.ErrNotFound) {
		return errors.New("git is not installed: " + install)
	}
	if err != nil {
		return fmt.Errorf("git version failed (%w): %s", err, install)
	}
	out := strings.TrimSpace(string(b))
	m := gitVersionRe.FindStringSubmatch(out)
	if m == nil {
		return fmt.Errorf("git version printed %q: %s", out, install)
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	if major < 2 || (major == 2 && minor < 45) {
		return fmt.Errorf("git %d.%d is too old: %s", major, minor, install)
	}
	return nil
}
