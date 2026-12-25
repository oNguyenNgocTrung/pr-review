package review

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testToken = "tok-secret-123"

func checkHeaders(t *testing.T, r *http.Request) {
	t.Helper()
	if r.Method != http.MethodGet {
		t.Errorf("method = %s, want GET", r.Method)
	}
	if got := r.Header.Get("Authorization"); got != "Bearer "+testToken {
		t.Errorf("Authorization = %q", got)
	}
	if got := r.Header.Get("Accept"); got != "application/vnd.github+json" {
		t.Errorf("Accept = %q", got)
	}
	if got := r.Header.Get("X-GitHub-Api-Version"); got != "2022-11-28" {
		t.Errorf("X-GitHub-Api-Version = %q", got)
	}
}

func TestPullRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkHeaders(t, r)
		if r.URL.Path != "/repos/o/r/pulls/7" {
			t.Errorf("path = %q", r.URL.Path)
		}
		fmt.Fprint(w, `{"number":7,"title":"Add thing","body":"does a thing","draft":true,
			"base":{"ref":"main","sha":"basesha"},"head":{"sha":"headsha"},"created_at":"2026-03-04T05:06:07Z"}`)
	}))
	defer srv.Close()

	c := Client{BaseURL: srv.URL, Token: testToken}
	pr, err := c.PullRequest(context.Background(), Target{Owner: "o", Repo: "r", Number: 7})
	if err != nil {
		t.Fatal(err)
	}
	want := PullRequest{Number: 7, Title: "Add thing", Body: "does a thing",
		BaseRef: "main", BaseSHA: "basesha", HeadSHA: "headsha", Draft: true,
		CreatedAt: time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)}
	if !reflect.DeepEqual(pr, want) {
		t.Errorf("got %+v, want %+v", pr, want)
	}
}

func TestPullRequestNullBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"number":7,"title":"T","body":null,"draft":false,
			"base":{"ref":"main","sha":"b"},"head":{"sha":"h"}}`)
	}))
	defer srv.Close()

	c := Client{BaseURL: srv.URL, Token: testToken}
	pr, err := c.PullRequest(context.Background(), Target{Owner: "o", Repo: "r", Number: 7})
	if err != nil {
		t.Fatal(err)
	}
	if pr.Body != "" {
		t.Errorf("Body = %q, want empty", pr.Body)
	}
}

func TestPullRequestNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}))
	defer srv.Close()

	c := Client{BaseURL: srv.URL, Token: testToken}
	_, err := c.PullRequest(context.Background(), Target{Owner: "o", Repo: "r", Number: 7})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestPullRequestHTTPError(t *testing.T) {
	body := strings.Repeat("x", 500)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, body, http.StatusInternalServerError)
	}))
	defer srv.Close()

	c := Client{BaseURL: srv.URL, Token: testToken}
	_, err := c.PullRequest(context.Background(), Target{Owner: "o", Repo: "r", Number: 7})
	if err == nil {
		t.Fatal("want error")
	}
	if !strings.Contains(err.Error(), "500") {
		t.Errorf("error lacks status: %v", err)
	}
	if strings.Contains(err.Error(), testToken) {
		t.Errorf("error leaks token: %v", err)
	}
	if strings.Contains(err.Error(), strings.Repeat("x", 201)) {
		t.Errorf("error carries more than 200 bytes of body: %d chars", len(err.Error()))
	}
}

func TestBotCommentsPagination(t *testing.T) {
	var base string
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkHeaders(t, r)
		atomic.AddInt32(&calls, 1)
		if r.URL.Path != "/repos/o/r/pulls/comments" {
			t.Errorf("path = %q", r.URL.Path)
		}
		q := r.URL.Query()
		if q.Get("per_page") != "100" || q.Get("sort") != "created" || q.Get("direction") != "desc" {
			t.Errorf("query = %q", r.URL.RawQuery)
		}
		if got, want := q.Get("since"), "2026-11-01T00:00:00Z"; got != want {
			t.Errorf("since = %q, want %q", got, want)
		}
		switch q.Get("page") {
		case "":
			w.Header().Set("Link", fmt.Sprintf(`<%s/repos/o/r/pulls/comments?per_page=100&sort=created&direction=desc&since=2026-11-01T00%%3A00%%3A00Z&page=2>; rel="next", <%s/last>; rel="last"`, base, base))
			fmt.Fprint(w, `[
			 {"user":{"login":"review-bot[bot]"},"pull_request_url":"https://api.github.com/repos/o/r/pulls/12",
			  "original_commit_id":"c1","path":"a.go","original_line":10,
			  "body":"## Cap check ignores assignee narrowing\n\nlong text","html_url":"https://github.com/o/r/pull/12#discussion_r1"},
			 {"user":{"login":"alice"},"pull_request_url":"https://api.github.com/repos/o/r/pulls/12",
			  "original_commit_id":"c1","path":"a.go","original_line":11,"body":"human","html_url":"u"},
			 {"user":{"login":"review-bot[bot]x"},"pull_request_url":"https://api.github.com/repos/o/r/pulls/12",
			  "original_commit_id":"c1","path":"a.go","original_line":12,"body":"lookalike","html_url":"u"}
			]`)
		case "2":
			fmt.Fprint(w, `[
			 {"user":{"login":"review-bot[bot]"},"pull_request_url":"https://api.github.com/repos/o/r/pulls/9",
			  "original_commit_id":"c2","path":"b/c.go","original_line":null,
			  "body":"\n  # Second finding \nmore","html_url":"https://github.com/o/r/pull/9#discussion_r2"},
			 {"user":{"login":"bob"},"pull_request_url":"https://api.github.com/repos/o/r/pulls/9",
			  "original_commit_id":"c2","path":"x","original_line":1,"body":"hi","html_url":"u"}
			]`)
		default:
			t.Errorf("unexpected page %q", q.Get("page"))
		}
	}))
	defer srv.Close()
	base = srv.URL

	c := Client{BaseURL: srv.URL, Token: testToken}
	since := time.Date(2026, 11, 1, 7, 0, 0, 0, time.FixedZone("x", 7*3600))
	got, err := c.BotComments(context.Background(), "o", "r", "review-bot[bot]", since)
	if err != nil {
		t.Fatal(err)
	}
	want := []BotComment{
		{PR: 12, CommitSHA: "c1", Path: "a.go", Line: 10, Title: "Cap check ignores assignee narrowing", URL: "https://github.com/o/r/pull/12#discussion_r1"},
		{PR: 9, CommitSHA: "c2", Path: "b/c.go", Line: 0, Title: "Second finding", URL: "https://github.com/o/r/pull/9#discussion_r2"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d comments %+v, want %d", len(got), got, len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("[%d] got %+v, want %+v", i, got[i], want[i])
		}
	}
	if n := atomic.LoadInt32(&calls); n != 2 {
		t.Errorf("calls = %d, want 2", n)
	}
}

func TestBotCommentsZeroSinceOmitted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.URL.Query()["since"]; ok {
			t.Errorf("since present: %q", r.URL.RawQuery)
		}
		fmt.Fprint(w, `[]`)
	}))
	defer srv.Close()

	c := Client{BaseURL: srv.URL, Token: testToken}
	got, err := c.BotComments(context.Background(), "o", "r", "review-bot[bot]", time.Time{})
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestBotCommentsRefusesForeignNextLink(t *testing.T) {
	var foreignHit int32
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&foreignHit, 1)
		fmt.Fprint(w, `[]`)
	}))
	defer foreign.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Link", fmt.Sprintf(`<%s/next>; rel="next"`, foreign.URL))
		fmt.Fprint(w, `[]`)
	}))
	defer srv.Close()

	c := Client{BaseURL: srv.URL, Token: testToken}
	_, err := c.BotComments(context.Background(), "o", "r", "review-bot[bot]", time.Time{})
	if err == nil {
		t.Fatal("want error for foreign next link")
	}
	if strings.Contains(err.Error(), testToken) {
		t.Errorf("error leaks token: %v", err)
	}
	if atomic.LoadInt32(&foreignHit) != 0 {
		t.Error("foreign host was contacted")
	}
}

func TestBotCommentsPageCap(t *testing.T) {
	var calls int32
	var base string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.Header().Set("Link", fmt.Sprintf(`<%s/repos/o/r/pulls/comments?page=n>; rel="next"`, base))
		fmt.Fprint(w, `[]`)
	}))
	defer srv.Close()
	base = srv.URL

	c := Client{BaseURL: srv.URL, Token: testToken}
	_, err := c.BotComments(context.Background(), "o", "r", "review-bot[bot]", time.Time{})
	if err == nil {
		t.Fatal("want error at page cap")
	}
	if n := atomic.LoadInt32(&calls); n != 50 {
		t.Errorf("calls = %d, want 50", n)
	}
}

func TestClientRefusesCrossHostRedirect(t *testing.T) {
	var otherHits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherHits.Add(1)
		fmt.Fprint(w, `{"number":7}`)
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusFound)
	}))
	defer srv.Close()

	for name, hc := range map[string]*http.Client{"default client": nil, "caller's client": {Timeout: 5 * time.Second}} {
		c := Client{BaseURL: srv.URL, Token: testToken, HTTP: hc}
		_, err := c.PullRequest(context.Background(), Target{Owner: "o", Repo: "r", Number: 7})
		if err == nil || !strings.Contains(err.Error(), "redirect") || strings.Contains(err.Error(), testToken) {
			t.Errorf("%s: err = %v, want a refused redirect without the token", name, err)
		}
	}
	if n := otherHits.Load(); n != 0 {
		t.Errorf("the other host got %d requests", n)
	}
}

func TestClientFollowsSameHostRedirects(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hop, _ := strconv.Atoi(r.URL.Query().Get("hop"))
		if want, _ := strconv.Atoi(r.URL.Query().Get("want")); hop < want {
			http.Redirect(w, r, fmt.Sprintf("/repos/o/r/pulls/7?want=%d&hop=%d", want, hop+1), http.StatusFound)
			return
		}
		checkHeaders(t, r)
		fmt.Fprint(w, `{"number":7,"base":{"sha":"b"},"head":{"sha":"h"}}`)
	}))
	defer srv.Close()
	for want, ok := range map[int]bool{1: true, 3: true, 4: false} {
		c := Client{BaseURL: srv.URL, Token: testToken}
		_, _, err := c.get(context.Background(), fmt.Sprintf("%s/repos/o/r/pulls/7?want=%d", srv.URL, want))
		if ok && err != nil {
			t.Errorf("%d redirects: %v", want, err)
		}
		if !ok && (err == nil || !strings.Contains(err.Error(), "redirect")) {
			t.Errorf("%d redirects: err = %v, want too many redirects", want, err)
		}
	}
}

// Only a failure that may be gone at the next try can pass by itself.
func TestGitHubErrorCanPass(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		header [2]string
		body   string
		want   bool
	}{
		"500":                       {status: 500, want: true},
		"503":                       {status: 503, want: true},
		"429":                       {status: 429, want: true},
		"408":                       {status: 408, want: true},
		"cut short":                 {status: 200, body: `{"login":"m`, want: true},
		"not JSON":                  {status: 200, body: `<html>`, want: true},
		"403, no request left":      {status: 403, header: [2]string{"X-RateLimit-Remaining", "0"}, want: true},
		"403, to be tried later":    {status: 403, header: [2]string{"Retry-After", "60"}, want: true},
		"403, which names a limit":  {status: 403, body: `{"message":"You have exceeded a secondary rate limit."}`, want: true},
		"403":                       {status: 403, header: [2]string{"X-RateLimit-Remaining", "12"}, body: `{"message":"Resource not accessible by integration"}`},
		"400":                       {status: 400},
		"401":                       {status: 401},
		"404":                       {status: 404},
		"422":                       {status: 422},
		"a user that has no login":  {status: 200, body: `{}`},
		"an answer of another kind": {status: 200, body: `{"login":7}`},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if tc.header[0] != "" {
				w.Header().Set(tc.header[0], tc.header[1])
			}
			w.WriteHeader(tc.status)
			fmt.Fprint(w, tc.body)
		}))
		_, err := Publisher{BaseURL: srv.URL}.Login(context.Background())
		srv.Close()
		var gitHub *GitHubError
		if !errors.As(err, &gitHub) || gitHub.CanPass() != tc.want {
			t.Errorf("%s: %v, want one that can pass: %t", name, err, tc.want)
		}
		if name != "503" {
			continue
		}
		_, err = Publisher{BaseURL: srv.URL}.Login(context.Background()) // nobody answers any more
		if !errors.As(err, &gitHub) || !gitHub.CanPass() {
			t.Errorf("no answer: %v, want one that can pass", err)
		}
	}
}
