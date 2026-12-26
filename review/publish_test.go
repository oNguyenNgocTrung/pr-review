package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const pubToken = "write-tok-777"

var pubTarget = Target{Owner: "o", Repo: "r", Number: 7, SHA: "abc123"}

func pubTokenFunc(context.Context) (string, error) { return pubToken, nil }

// pubServer answers every request with status and body and hands the request
// and its decoded JSON body to check.
func pubServer(t *testing.T, status int, answer string, check func(r *http.Request, body map[string]any)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+pubToken {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("Accept"); got != "application/vnd.github+json" {
			t.Errorf("Accept = %q", got)
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Errorf("request body is not JSON: %v", err)
			}
		}
		if check != nil {
			check(r, body)
		}
		w.WriteHeader(status)
		io.WriteString(w, answer)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func wantEq(t *testing.T, what string, got, want any) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func TestCreateReview(t *testing.T) {
	srv := pubServer(t, 200, `{"id": 11, "html_url": "https://github.com/o/r/pull/7#r11", "body": "B", "commit_id": "abc123"}`,
		func(r *http.Request, b map[string]any) {
			wantEq(t, "method", r.Method, "POST")
			wantEq(t, "path", r.URL.Path, "/repos/o/r/pulls/7/reviews")
			wantEq(t, "commit_id", b["commit_id"], "abc123")
			wantEq(t, "event", b["event"], "COMMENT")
			wantEq(t, "body", b["body"], "B")
			cs := b["comments"].([]any)
			wantEq(t, "comments", len(cs), 1)
			c := cs[0].(map[string]any)
			wantEq(t, "path", c["path"], "a/b.go")
			wantEq(t, "line", c["line"], 12)
			wantEq(t, "side", c["side"], "RIGHT")
			wantEq(t, "comment body", c["body"], "C")
		})
	p := Publisher{BaseURL: srv.URL, TokenFunc: pubTokenFunc}
	got, err := p.CreateReview(context.Background(), pubTarget,
		Review{Body: "B", Comments: []Inline{{Path: "a/b.go", Line: 12, Body: "C"}}})
	if err != nil {
		t.Fatal(err)
	}
	want := PostedReview{ID: 11, URL: "https://github.com/o/r/pull/7#r11", Body: "B", CommitSHA: "abc123"}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestCreateReviewUnprocessable(t *testing.T) {
	srv := pubServer(t, 422, `{"message":"Unprocessable"}`, nil)
	p := Publisher{BaseURL: srv.URL, TokenFunc: pubTokenFunc}
	_, err := p.CreateReview(context.Background(), pubTarget, Review{Body: "B"})
	if !errors.Is(err, ErrUnprocessable) {
		t.Fatalf("err = %v, want ErrUnprocessable", err)
	}
}

func TestReviews(t *testing.T) {
	srv := pubServer(t, 200, `[{"id":1,"html_url":"u1","body":"b1","commit_id":"c1","submitted_at":"2026-12-01T10:00:00Z","user":{"login":"pr-review[bot]","type":"Bot"}},{"id":2,"html_url":"u2","body":"b2","commit_id":"c2","submitted_at":null,"user":{"login":"dev","type":"User"}}]`,
		func(r *http.Request, _ map[string]any) {
			wantEq(t, "method", r.Method, "GET")
			wantEq(t, "path", r.URL.Path, "/repos/o/r/pulls/7/reviews")
			wantEq(t, "per_page", r.URL.Query().Get("per_page"), "100")
		})
	p := Publisher{BaseURL: srv.URL, TokenFunc: pubTokenFunc}
	got, err := p.Reviews(context.Background(), pubTarget)
	if err != nil {
		t.Fatal(err)
	}
	want := []PostedReview{
		{ID: 1, URL: "u1", Body: "b1", CommitSHA: "c1", Author: "pr-review[bot]", AuthorType: "Bot", At: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)},
		{ID: 2, URL: "u2", Body: "b2", CommitSHA: "c2", Author: "dev", AuthorType: "User"},
	}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestReviewCommentsPaginates(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wantEq(t, "path", r.URL.Path, "/repos/o/r/pulls/7/comments")
		if r.URL.Query().Get("page") == "" {
			wantEq(t, "per_page", r.URL.Query().Get("per_page"), "100")
			w.Header().Set("Link", fmt.Sprintf(`<%s/repos/o/r/pulls/7/comments?per_page=100&page=2>; rel="next"`, srv.URL))
			io.WriteString(w, `[{"id":1,"pull_request_review_id":10,"user":{"login":"bot"},"body":"first","created_at":"2026-12-01T10:00:00Z","reactions":{"total_count":4,"+1":2,"-1":1,"laugh":1}}]`)
			return
		}
		io.WriteString(w, `[{"id":2,"pull_request_review_id":11,"in_reply_to_id":1,"user":{"login":"human"},"body":"reply","created_at":"2026-12-01T11:00:00Z"}]`)
	}))
	t.Cleanup(srv.Close)
	p := Publisher{BaseURL: srv.URL, TokenFunc: pubTokenFunc}
	got, err := p.ReviewComments(context.Background(), pubTarget)
	if err != nil {
		t.Fatal(err)
	}
	want := []ThreadComment{
		{ID: 1, ReviewID: 10, Author: "bot", Body: "first", At: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), Up: 2, Down: 1},
		{ID: 2, ReviewID: 11, InReplyTo: 1, Author: "human", Body: "reply", At: time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC)},
	}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestPublisherRefusesCrossHostRedirect(t *testing.T) {
	var hits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	t.Cleanup(other.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/x", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)
	p := Publisher{BaseURL: srv.URL, TokenFunc: pubTokenFunc, HTTP: &http.Client{}}
	_, err := p.CreateReview(context.Background(), pubTarget, Review{Body: "B"})
	if err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("err = %v, want a redirect refusal", err)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("other host saw %d requests", n)
	}
}

func TestPublisherErrorHidesToken(t *testing.T) {
	// The token sits across the maxErrBody cut as well as before it.
	echo := strings.Repeat("x", maxErrBody-5) + pubToken + " " + pubToken
	srv := pubServer(t, 500, echo, nil)
	p := Publisher{BaseURL: srv.URL, TokenFunc: pubTokenFunc}
	_, err := p.CreateReview(context.Background(), pubTarget, Review{Body: "B"})
	if err == nil {
		t.Fatal("want an error")
	}
	if strings.Contains(err.Error(), pubToken) || strings.Contains(err.Error(), pubToken[:6]) {
		t.Errorf("error shows the token: %v", err)
	}
	if !strings.Contains(err.Error(), "500") {
		t.Errorf("error lacks the status: %v", err)
	}
}

func TestPullRequestState(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"number":7,"state":"closed","merged":true,"head":{"sha":"h"},"base":{"ref":"main","sha":"b"}}`)
	}))
	t.Cleanup(srv.Close)
	pr, err := Client{BaseURL: srv.URL}.PullRequest(context.Background(), pubTarget)
	if err != nil {
		t.Fatal(err)
	}
	if pr.State != "closed" || !pr.Merged {
		t.Errorf("State = %q, Merged = %v", pr.State, pr.Merged)
	}
}

func TestClientTokenFuncPerRequest(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		io.WriteString(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	n := 0
	c := Client{BaseURL: srv.URL, Token: "static", TokenFunc: func(context.Context) (string, error) {
		n++
		return fmt.Sprintf("dyn-%d", n), nil
	}}
	for i := 0; i < 2; i++ {
		if _, err := c.PullRequest(context.Background(), pubTarget); err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != 2 || seen[0] != "Bearer dyn-1" || seen[1] != "Bearer dyn-2" {
		t.Errorf("Authorization headers = %q", seen)
	}
}

func TestErrSnippetNeverShowsToken(t *testing.T) {
	tok := "tok-0123456789-abcdefghijklmnopqrstuvwx" // 39 bytes
	cases := map[string]string{
		"second copy starts past the cut": tok + strings.Repeat("x", 161) + tok,
		"body ends in a partial token":    strings.Repeat("x", maxErrBody-10) + tok[:25],
		"token straddles the cut":         strings.Repeat("x", maxErrBody-5) + tok,
		"many copies":                     strings.Repeat(tok+" ", 50),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			got := errSnippet(strings.NewReader(body), tok)
			if len(got) > maxErrBody {
				t.Errorf("snippet is %d bytes", len(got))
			}
			for n := minTokenPrefix; n <= len(tok); n++ {
				if strings.Contains(got, tok[:n]) {
					t.Fatalf("snippet shows %d token bytes: %q", n, got)
				}
			}
		})
	}
}

func TestPublisherErrorHidesTokenSecondCopy(t *testing.T) {
	tok := "tok-0123456789-abcdefghijklmnopqrstuvwx"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		io.WriteString(w, tok+strings.Repeat("x", 161)+tok)
	}))
	t.Cleanup(srv.Close)
	p := Publisher{BaseURL: srv.URL, TokenFunc: func(context.Context) (string, error) { return tok, nil }}
	_, err := p.CreateReview(context.Background(), pubTarget, Review{Body: "B"})
	if err == nil || strings.Contains(err.Error(), tok[:8]) {
		t.Errorf("err = %v", err)
	}
}

func TestClientErrorHidesToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		io.WriteString(w, "boom "+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	}))
	t.Cleanup(srv.Close)
	clients := map[string]Client{
		"Token":     {BaseURL: srv.URL, Token: pubToken},
		"TokenFunc": {BaseURL: srv.URL, TokenFunc: pubTokenFunc},
	}
	for name, c := range clients {
		t.Run(name, func(t *testing.T) {
			_, err := c.PullRequest(context.Background(), pubTarget)
			if err == nil || !strings.Contains(err.Error(), "500") {
				t.Fatalf("err = %v", err)
			}
			if strings.Contains(err.Error(), pubToken) {
				t.Errorf("error shows the token: %v", err)
			}
		})
	}
}

func TestTokenFuncErrorSendsNothing(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	t.Cleanup(srv.Close)
	boom := errors.New("no token today")
	fail := func(context.Context) (string, error) { return "", boom }
	_, err := Publisher{BaseURL: srv.URL, TokenFunc: fail}.CreateReview(context.Background(), pubTarget, Review{Body: "B"})
	if !errors.Is(err, boom) {
		t.Errorf("Publisher err = %v", err)
	}
	_, err = Client{BaseURL: srv.URL, TokenFunc: fail}.PullRequest(context.Background(), pubTarget)
	if !errors.Is(err, boom) {
		t.Errorf("Client err = %v", err)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("%d requests were sent", n)
	}
}

func TestPublisherNotFound(t *testing.T) {
	srv := pubServer(t, 404, `{"message":"Not Found"}`, nil)
	p := Publisher{BaseURL: srv.URL, TokenFunc: pubTokenFunc}
	if _, err := p.Reviews(context.Background(), pubTarget); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

func TestPublisherRefusesCrossHostNextLink(t *testing.T) {
	var hits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	t.Cleanup(other.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Link", fmt.Sprintf(`<%s/next>; rel="next"`, other.URL))
		io.WriteString(w, `[]`)
	}))
	t.Cleanup(srv.Close)
	p := Publisher{BaseURL: srv.URL, TokenFunc: pubTokenFunc}
	if _, err := p.Reviews(context.Background(), pubTarget); err == nil || !strings.Contains(err.Error(), "different host") {
		t.Errorf("Reviews err = %v", err)
	}
	if _, err := p.ReviewComments(context.Background(), pubTarget); err == nil || !strings.Contains(err.Error(), "different host") {
		t.Errorf("ReviewComments err = %v", err)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("other host saw %d requests", n)
	}
}

func TestReviewsPaginates(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "" {
			w.Header().Set("Link", fmt.Sprintf(`<%s/repos/o/r/pulls/7/reviews?per_page=100&page=2>; rel="next"`, srv.URL))
			io.WriteString(w, `[{"id":1,"commit_id":"c1"}]`)
			return
		}
		io.WriteString(w, `[{"id":2,"commit_id":"c2"}]`)
	}))
	t.Cleanup(srv.Close)
	got, err := Publisher{BaseURL: srv.URL, TokenFunc: pubTokenFunc}.Reviews(context.Background(), pubTarget)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != 1 || got[1].ID != 2 {
		t.Errorf("got %+v", got)
	}
}
