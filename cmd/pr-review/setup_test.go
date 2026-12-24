package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestMain keeps the tests away from the real home folder and the real gh
// login: HOME is a scratch folder, and a gh that is not logged in comes first
// on PATH.
func TestMain(m *testing.M) {
	code, err := isolated(m)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		code = 1
	}
	os.Exit(code)
}

func isolated(m *testing.M) (int, error) {
	// The go command, which builds the fake claude, finds its caches from HOME.
	for _, k := range []string{"GOCACHE", "GOPATH", "GOMODCACHE"} {
		v, err := exec.Command("go", "env", k).Output()
		if err != nil {
			return 0, fmt.Errorf("go env %s: %w", k, err)
		}
		os.Setenv(k, strings.TrimSpace(string(v)))
	}
	dir, err := os.MkdirTemp("", "pr-review-test")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(dir)
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		return 0, err
	}
	os.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	os.Setenv("HOME", filepath.Join(dir, "home"))
	return m.Run(), nil
}

// fakeGitHub makes h the GitHub API and remotes the folder repositories are
// fetched from, until the test ends.
func fakeGitHub(t *testing.T, remotes string, h http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(h)
	api, remote := githubAPI, remoteBase
	githubAPI, remoteBase = srv.URL, remotes
	t.Cleanup(func() {
		srv.Close()
		githubAPI, remoteBase = api, remote
	})
}

// noGitHub fails the test on any request to GitHub.
func noGitHub(t *testing.T) {
	t.Helper()
	fakeGitHub(t, filepath.Join(t.TempDir(), "none"), func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
	})
}

// command runs the command line and returns its exit code and all it printed.
func command(args ...string) (int, string) {
	var out bytes.Buffer
	code := run(context.Background(), args, &out, &out)
	return code, out.String()
}

// script writes an executable shell script and returns its path.
func script(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// pathWith is a PATH that holds only the named programs of the current one.
func pathWith(t *testing.T, programs ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range programs {
		p, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(p, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}
