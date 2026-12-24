package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oNguyenNgocTrung/pr-review/review"
)

func TestRunBadVerifyConcurrency(t *testing.T) {
	for _, v := range []string{"0", "13", "-1", "x", "2.5"} {
		t.Setenv("PR_REVIEW_VERIFY_CONCURRENCY", v)
		t.Setenv("GH_TOKEN", "")
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{"run", "-repo", "o/r", "-pr", "1"}, &stdout, &stderr)
		if code != 1 || !strings.Contains(stderr.String(), "PR_REVIEW_VERIFY_CONCURRENCY must be") ||
			!strings.Contains(stderr.String(), "usage:") {
			t.Errorf("%q: code %d, stderr %q; want 1 and an error with usage", v, code, stderr.String())
		}
	}
}

func TestUsageNamesVerifyConcurrency(t *testing.T) {
	if !strings.Contains(usage, "PR_REVIEW_VERIFY_CONCURRENCY") {
		t.Errorf("usage lacks PR_REVIEW_VERIFY_CONCURRENCY")
	}
}

func TestReportTiming(t *testing.T) {
	res := review.ReplayResult{Stages: []review.Stage{{Name: "hunt"}}, Timing: review.Timing{
		SyncMS: 2000, PrepareMS: 5000, HuntMS: 124_000, VerifyMS: 80_000, TotalMS: 217_000}}
	var out bytes.Buffer
	report(&out, res, false)
	if want := "\ntiming    sync 2s · prepare 5s · hunt 2m4s · verify 1m20s · total 3m37s\n"; !strings.Contains(out.String(), want) {
		t.Errorf("output lacks %q:\n%s", want, out.String())
	}
}

func TestReportSkipped(t *testing.T) {
	res := review.ReplayResult{Skipped: review.SkippedDocsOnly, Context: "/out/k.context"}
	var out bytes.Buffer
	if code := report(&out, res, false); code != 0 {
		t.Errorf("exit %d", code)
	}
	if want := "\nskipped   only documentation changed: no review\n"; !strings.Contains(out.String(), want) ||
		strings.Contains(out.String(), "gate") || strings.Contains(out.String(), "stages") {
		t.Errorf("output = %q, want the skip and no review summary", out.String())
	}
}

// Candidates the verifier rated "not worth reporting" are in Data.Rejected, so
// the rejected count includes them.
func TestReportCountsNotWorthReportingAsRejected(t *testing.T) {
	res := review.ReplayResult{Data: review.Data{Rejected: []review.Rejected{
		{Title: "a", Reason: "guarded in app/a.rb:2"},
		{Title: "b", Reason: "confirmed but not worth reporting: only the README is stale"},
	}}}
	var out bytes.Buffer
	report(&out, res, false)
	if want := "findings  0 open (P0 0, P1 0, P2 0), 2 rejected, 0 inline\n"; !strings.Contains(out.String(), want) {
		t.Errorf("output lacks %q:\n%s", want, out.String())
	}
}

func TestReportPrintsSubmodules(t *testing.T) {
	res := review.ReplayResult{Submodules: []review.Submodule{
		{Path: "extmod", SHA: "1111111111111111111111111111111111111111", Reason: "no URL in .gitmodules"},
		{Path: "server", Repo: "o/server", SHA: "abcdef0123456789abcdef0123456789abcdef01", Loaded: true, Files: 42, OnDefaultBranch: true},
		{Path: "side", Repo: "o/server", SHA: "1234567890123456789012345678901234567890", Loaded: true, Files: 3, Changed: true},
		{Path: "other", SHA: "1111111111111111111111111111111111111111", Reason: "repository not allowed", Changed: true},
	}}
	var out bytes.Buffer
	report(&out, res, false)
	for _, want := range []string{
		"\nsubmodule \"extmod\" not loaded: \"no URL in .gitmodules\"\n",
		"\nsubmodule \"server\" o/server@abcdef0 loaded 42 files default-branch\n",
		"\nsubmodule \"side\" o/server@1234567 loaded 3 files not-on-default-branch changed\n",
		"\nsubmodule \"other\" not loaded changed: \"repository not allowed\"\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

func TestRunBadCompanion(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	for _, args := range [][]string{
		{"-companion", "o/server"}, {"-companion", "o/server:"}, {"-companion", "o/s/x:p"},
		{"-companion", "o/server:../x"}, {"-companion", "o/server:.pr-review/x"}, {"-companion", "o/server:."},
		{"-companion", "o/server:./"}, {"-companion", "o/server:a/.."}, {"-companion", "o/server:a/../b"},
	} {
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), append([]string{"run", "-repo", "o/r", "-pr", "1"}, args...), &stdout, &stderr)
		if code != 1 || !strings.Contains(stderr.String(), "usage:") || !strings.Contains(stderr.String(), "companion") {
			t.Errorf("%q: code %d, stderr %q; want 1 with usage", args, code, stderr.String())
		}
	}
	t.Setenv("PR_REVIEW_COMPANIONS", "o/server:srv, bad")
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"run", "-repo", "o/r", "-pr", "1"}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "PR_REVIEW_COMPANIONS") || !strings.Contains(stderr.String(), "usage:") {
		t.Errorf("bad env: code %d, stderr %q", code, stderr.String())
	}
}

func TestReportPrintsCompanions(t *testing.T) {
	asOf, _ := time.Parse(time.RFC3339, "2026-01-01T00:00:00Z")
	res := review.ReplayResult{CompanionsAsOf: asOf, ConfigProblem: ".github/pr-review.yml is not valid YAML",
		Companions: []review.Companion{
			{Path: "api", Repo: "o/api", SHA: "abcdef0123456789abcdef0123456789abcdef01", Loaded: true, Files: 12},
			{Path: "web", Repo: "o/web", Reason: "repository not allowed"},
		}}
	var out bytes.Buffer
	report(&out, res, false)
	for _, want := range []string{
		"\nconfig    \".github/pr-review.yml is not valid YAML\"\n",
		"\ncompanion \"api\" o/api@abcdef0 loaded 12 files (as of 2026-01-01T00:00:00Z)\n",
		"\ncompanion \"web\" not loaded: \"repository not allowed\"\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

func TestReportPrintsCompanionAsOfNote(t *testing.T) {
	asOf, _ := time.Parse(time.RFC3339, "2026-01-01T00:00:00Z")
	res := review.ReplayResult{CompanionsAsOf: asOf, CompanionsAsOfNote: "pull request creation time unknown",
		Companions: []review.Companion{{Path: "srv\tx", Repo: "o/s", SHA: "abcdef0123456789abcdef0123456789abcdef01", Loaded: true, Files: 1}}}
	var out bytes.Buffer
	report(&out, res, false)
	want := "\ncompanion \"srv\\tx\" o/s@abcdef0 loaded 1 files (as of 2026-01-01T00:00:00Z; pull request creation time unknown)\n"
	if !strings.Contains(out.String(), want) {
		t.Errorf("output lacks %q:\n%s", want, out.String())
	}
}

func TestReportWarnings(t *testing.T) {
	res := review.ReplayResult{Workspace: "/w/o__r-7-aaaaaaaaaaaa-r1-1",
		Warnings: []string{"review: replay: remove workspace: busy", "second"}}
	var out bytes.Buffer
	report(&out, res, false)
	for _, want := range []string{"\nwarning   review: replay: remove workspace: busy\n", "\nwarning   second\n",
		"\nworkspace /w/o__r-7-aaaaaaaaaaaa-r1-1\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}

func TestMaintain(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	work, mirrors := t.TempDir(), t.TempDir()
	stale := filepath.Join(work, "o__r-7-aaaaaaaaaaaa-r1-1764633600000000000")
	fresh := filepath.Join(work, "o__r-7-aaaaaaaaaaaa-r1-1764633600000000001")
	for _, p := range []string{stale, fresh} {
		if err := os.MkdirAll(filepath.Join(p, "app"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-7 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	mirror := filepath.Join(mirrors, "o", "r.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", mirror).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}

	tmpPack := filepath.Join(mirror, "objects", "pack", "tmp_pack_x")
	out := t.TempDir()
	tmpReview := filepath.Join(out, ".o__r-7-aaaaaaaaaaaa-r1.md.42.tmp")
	for _, p := range []string{tmpPack, tmpReview} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"maintain", "-work", work, "-mirror", mirrors, "-out", out, "-older-than", "6h"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, stderr.String())
	}
	for _, want := range []string{"removed   " + stale + "\n", "removed   " + tmpReview + "\n", "removed   " + tmpPack + "\n", "repacked  o/r\n"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, stdout.String())
		}
	}
	if _, err := os.Stat(stale); err == nil {
		t.Errorf("stale Workspace left")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Errorf("fresh Workspace removed: %v", err)
	}
	for _, c := range []struct {
		args []string
		msg  string
	}{
		{[]string{"maintain", "-older-than", "0s"}, "-older-than must be at least 1h0m0s"},
		{[]string{"maintain", "-older-than", "30m"}, "-older-than must be at least 1h0m0s"},
		{[]string{"maintain", "extra"}, "maintain takes no arguments"},
	} {
		stderr.Reset()
		if code := run(context.Background(), c.args, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), c.msg) {
			t.Errorf("%q: code %d, stderr %q; want 1 and %q", c.args, code, stderr.String(), c.msg)
		}
	}
}

func TestRunPostExcludesRound(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"run", "-repo", "o/r", "-pr", "1", "-post", "-round", "2"}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "leave out -round") {
		t.Errorf("code %d, stderr %q", code, stderr.String())
	}
}

// TestRunPostRounds runs the command against a fake GitHub: a saved result is
// posted without calling Claude, then a new commit's run without -post is the
// Round -post would run.
func TestRunPostRounds(t *testing.T) {
	const sha1, sha2 = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	head, posts := sha1, 0
	var reviews []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var v any
		switch r.Method + " " + r.URL.Path {
		case "GET /user":
			v = map[string]any{"login": "me"}
		case "GET /repos/o/r/pulls/7":
			v = map[string]any{"number": 7, "state": "open", "base": map[string]any{"ref": "main", "sha": sha2}, "head": map[string]any{"sha": head}}
		case "GET /repos/o/r/pulls/7/reviews":
			v = reviews
		case "GET /repos/o/r/pulls/7/comments":
			v = []any{}
		case "POST /repos/o/r/pulls/7/reviews":
			posts++
			var b map[string]any
			json.NewDecoder(r.Body).Decode(&b)
			rv := map[string]any{"id": 5, "html_url": "https://x/r/5", "body": b["body"], "commit_id": b["commit_id"],
				"user": map[string]any{"login": "me", "type": "User"}}
			reviews, v = append(reviews, rv), rv
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		json.NewEncoder(w).Encode(v)
	}))
	t.Cleanup(srv.Close)
	api, remote := githubAPI, remoteBase
	githubAPI, remoteBase = srv.URL, filepath.Join(t.TempDir(), "none") // a Round that starts fails at its fetch
	t.Cleanup(func() { githubAPI, remoteBase = api, remote })
	clearEnv(t)
	t.Setenv("GH_TOKEN", "tok")
	t.Setenv("PR_REVIEW_MIN_FREE_MB", "1")
	t.Setenv("CLAUDE_BIN", "/nonexistent/claude")

	dir := t.TempDir()
	target := review.Target{Owner: "o", Repo: "r", Number: 7, SHA: sha1}
	res := review.ReplayResult{Target: target, BaseRef: "main", Open: []review.Finding{{ID: "one", Severity: "P2", Path: "a.go", Line: 1}}}
	res.BaseSHA, res.Language = sha2, review.ReviewLanguage{Setting: review.AutoLanguage}
	res.Review.Body = "body\n<!-- pr-review:v1 round=1 head=" + sha1 + " -->"
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, target.Key(1)+".json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := func(extra ...string) (int, string) {
		var out bytes.Buffer
		args := append([]string{"run", "-repo", "o/r", "-pr", "7", "-out", dir, "-work", filepath.Join(dir, "w"), "-mirror", filepath.Join(dir, "m")}, extra...)
		return run(context.Background(), args, &out, &out), out.String()
	}
	if code, out := cmd("-post"); code != 0 || posts != 1 || !strings.Contains(out, "posted    round 1 as me: https://x/r/5") {
		t.Fatalf("code %d, %d posts:\n%s", code, posts, out)
	}
	if code, out := cmd("-post"); code != 0 || posts != 1 || !strings.Contains(out, "already, round 1") {
		t.Errorf("again: code %d, %d posts:\n%s", code, posts, out)
	}
	head = sha2
	if code, out := cmd(); code != 1 || posts != 1 || !strings.Contains(out, "round     2: 1 earlier findings to recheck") {
		t.Errorf("dry run: code %d, %d posts:\n%s", code, posts, out)
	}
	if code, out := cmd("-post"); code != 1 || posts != 1 || !strings.Contains(out, "no saved result, reviewing now and posting") {
		t.Errorf("new commit: code %d, %d posts:\n%s", code, posts, out)
	}
}
