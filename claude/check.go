package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// RequiredFlags are the flags of Args that an older Claude Code lacks.
var RequiredFlags = []string{"--restricted", "--tools", "--json-schema"}

// MissingFlags returns the RequiredFlags that the --help of Claude Code does
// not list. It starts no session.
func (r Runner) MissingFlags(ctx context.Context) ([]string, error) {
	help, err := r.output(ctx, "--help")
	if err != nil {
		return nil, fmt.Errorf("claude --help failed (%w)", err)
	}
	var missing []string
	for _, f := range RequiredFlags {
		// Whole: --tools is not part of --tools-only.
		if !regexp.MustCompile(`(?:^|[^\w-])` + regexp.QuoteMeta(f) + `(?:[^\w-]|$)`).Match(help) {
			missing = append(missing, f)
		}
	}
	return missing, nil
}

// LoggedIn reports whether Claude Code is logged in, as claude auth status
// says. It fails when that gives no answer. It starts no session and spends no
// usage, but only on a Claude Code without MissingFlags: one that does not know
// the command takes it for a prompt.
func (r Runner) LoggedIn(ctx context.Context) (bool, error) {
	// The exit code is not 0 when logged out: what counts is the answer.
	out, err := r.output(ctx, "auth", "status", "--json")
	var status struct {
		LoggedIn *bool `json:"loggedIn"`
	}
	if json.Unmarshal(out, &status) == nil && status.LoggedIn != nil {
		return *status.LoggedIn, nil
	}
	if err == nil {
		err = errors.New("no loggedIn in its answer")
	}
	return false, fmt.Errorf("cannot read claude auth status (%w)", err)
}

// output runs Claude Code with args, in the environment Run gives it, and
// returns what it printed, also when it fails.
func (r Runner) output(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, r.Bin, args...)
	cmd.Env = r.env()
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if errors.Is(err, exec.ErrWaitDelay) { // it ended well; what it started holds its output
		err = nil
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	return []byte(strings.TrimSpace(string(out))), err
}
