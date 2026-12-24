package main

import (
	"errors"
	"flag"
	"fmt"
	"net/url"
	"strings"

	"github.com/oNguyenNgocTrung/pr-review/review"
)

// parseMixed parses args with fs and returns the arguments that are not
// flags. Unlike fs.Parse it goes on after such an argument, so flags may come
// before or after it.
func parseMixed(fs *flag.FlagSet, args []string) ([]string, error) {
	var rest []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return rest, nil
		}
		rest, args = append(rest, fs.Arg(0)), fs.Args()[1:]
	}
}

// namedPullRequest is the pull request run is asked to review, without its
// SHA: the one of the URL, or the one of -repo and -pr. Given both, they must
// agree. Without a URL the number is not checked.
func namedPullRequest(urls []string, repoFlag string, pr int, repoSet, prSet bool) (review.Target, error) {
	switch {
	case len(urls) > 1:
		return review.Target{}, fmt.Errorf("run takes one pull request, got %q", urls)
	case len(urls) == 1:
		t, err := parsePullRequestURL(urls[0])
		if err != nil {
			return t, err
		}
		if repoSet && !strings.EqualFold(repoFlag, t.Owner+"/"+t.Repo) {
			return t, fmt.Errorf("-repo %s is not the repository of %s", repoFlag, urls[0])
		}
		if prSet && pr != t.Number {
			return t, fmt.Errorf("-pr %d is not the pull request of %s", pr, urls[0])
		}
		return t, nil
	case !repoSet && !prSet:
		return review.Target{}, errors.New("name the pull request: its URL, or -repo and -pr")
	}
	owner, repo, ok := splitRepo(repoFlag)
	if !ok {
		return review.Target{}, errors.New("-repo must be owner/repo")
	}
	return review.Target{Owner: owner, Repo: repo, Number: pr}, nil
}

// parsePullRequestURL reads https://github.com/<owner>/<repo>/pull/<n>. What
// follows the number (a path such as /files, a query, a fragment) is ignored.
func parsePullRequestURL(s string) (review.Target, error) {
	notPR := fmt.Errorf("%q is not a pull request URL like https://github.com/acme/app/pull/12", s)
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return review.Target{}, notPR
	}
	if !strings.EqualFold(u.Host, "github.com") {
		return review.Target{}, fmt.Errorf("%q is on %q: only github.com is supported", s, u.Host)
	}
	parts := strings.Split(u.EscapedPath(), "/") // "", owner, repo, "pull", number, ...
	if len(parts) < 5 || parts[3] != "pull" {
		return review.Target{}, notPR
	}
	t, err := review.ParseArgs(parts[1] + "/" + parts[2] + "#" + parts[4] + "@" + strings.Repeat("0", 40))
	if err != nil {
		return review.Target{}, notPR
	}
	t.SHA = ""
	return t, nil
}
