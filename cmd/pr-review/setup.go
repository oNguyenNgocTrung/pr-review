package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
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
