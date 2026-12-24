// Package review reviews one pull request at one commit with Claude. Replay
// runs a Round: it fetches the commit into a mirror, builds a Workspace of
// source files, makes the hunt, recheck and verify calls, checks every quote
// and writes the Review to local files. LocalPoster posts a Review on the pull
// request and works out the next Round.
//
// The API is not stable before version 1.0.
package review

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var (
	// ErrBadArgs means the argument string is not exactly owner/repo#N@sha.
	ErrBadArgs = errors.New("review: args must be owner/repo#N@<40-hex sha>")
	// ErrRepoNotAllowed means the repository is not on the Allow list.
	ErrRepoNotAllowed = errors.New("review: repo not allowed")
)

var argsRe = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9-]{0,38})/([A-Za-z0-9._-]{1,100})#([1-9][0-9]{0,6})@([0-9a-f]{40})$`)

// Target identifies one pull request at one exact commit.
type Target struct {
	Owner, Repo string
	Number      int
	SHA         string
}

// ParseArgs parses "owner/repo#N@sha". The whole string must match.
func ParseArgs(args string) (Target, error) {
	m := argsRe.FindStringSubmatch(args)
	if m == nil || m[2] == "." || m[2] == ".." {
		return Target{}, ErrBadArgs
	}
	n, err := strconv.Atoi(m[3])
	if err != nil {
		return Target{}, ErrBadArgs
	}
	return Target{Owner: m[1], Repo: m[2], Number: n, SHA: m[4]}, nil
}

// String returns owner/repo#N@sha.
func (t Target) String() string {
	return fmt.Sprintf("%s/%s#%d@%s", t.Owner, t.Repo, t.Number, t.SHA)
}

// Key names one Round of t in file and directory names:
// "<owner>__<repo>-<N>-<first 12 chars of sha>-r<round>", owner and repo in
// lowercase. A valid owner (see ParseArgs) never holds "_", so the first "__"
// always ends it; for a valid Target the key holds only [a-z0-9._-].
func (t Target) Key(round int) string {
	sha := t.SHA
	if len(sha) > 12 {
		sha = sha[:12]
	}
	return fmt.Sprintf("%s__%s-%d-%s-r%d", strings.ToLower(t.Owner), strings.ToLower(t.Repo), t.Number, sha, round)
}

// Short returns owner-repo-N-<first 7 chars of sha>, for display only: two
// targets may share it (see Key).
func (t Target) Short() string {
	sha := t.SHA
	if len(sha) > 7 {
		sha = sha[:7]
	}
	return fmt.Sprintf("%s-%s-%d-%s", t.Owner, t.Repo, t.Number, sha)
}

// Allow is a list of entries that may be reviewed or
// loaded as context: "owner/repo" for one
// repository, "owner/*" for every repository of an owner.
type Allow []string

// Check returns ErrRepoNotAllowed unless t's repo is listed, or its owner is
// listed as "owner/*". Comparison is case-insensitive, as GitHub names are.
func (a Allow) Check(t Target) error {
	full := t.Owner + "/" + t.Repo
	for _, r := range a {
		if strings.EqualFold(r, full) {
			return nil
		}
		if owner, ok := strings.CutSuffix(r, "/*"); ok && owner != "" && !strings.ContainsAny(owner, "*/") &&
			!strings.Contains(t.Repo, "/") && strings.EqualFold(owner, t.Owner) {
			return nil
		}
	}
	return fmt.Errorf("%w: %s/%s", ErrRepoNotAllowed, t.Owner, t.Repo)
}
