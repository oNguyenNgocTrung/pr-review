package review

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	defaultBaseURL = "https://api.github.com"
	maxPages       = 50
	maxErrBody     = 200
)

// ErrNotFound means GitHub answered 404 (missing PR, or no access to it).
var ErrNotFound = errors.New("review: github: not found")

// ErrUnauthorized means GitHub answered 401: it refuses the token itself.
var ErrUnauthorized = errors.New("review: github: status 401")

// ErrForbidden means GitHub answered 403 for another reason than a rate limit:
// the token may not do that.
var ErrForbidden = errors.New("review: github: status 403")

// GitHubError is why GitHub did not do what it was asked: it could not be
// reached, or gave an error or an answer that cannot be read.
type GitHubError struct{ err error }

func (e *GitHubError) Error() string { return e.err.Error() }
func (e *GitHubError) Unwrap() error { return e.err }

// CanPass is whether the same request may work later with nothing changed: there
// was no answer or one that was cut short, GitHub had an error of its own, or a
// rate limit was reached. Else GitHub refused what it was asked.
func (e *GitHubError) CanPass() bool {
	var passing *passingError
	var notJSON *json.SyntaxError
	return errors.As(e.err, &passing) || errors.As(e.err, &notJSON)
}

// passingError marks an error of a request that can pass (see CanPass).
type passingError struct{ err error }

func (e *passingError) Error() string { return e.err.Error() }
func (e *passingError) Unwrap() error { return e.err }

// statusCanPass is whether an answer with an error status can pass. A 403 is a
// rate limit when its headers or its message say so, else a refusal.
func statusCanPass(status int, h http.Header, msg string) bool {
	switch {
	case status >= 500, status == http.StatusTooManyRequests, status == http.StatusRequestTimeout:
		return true
	case status == http.StatusForbidden:
		return h.Get("Retry-After") != "" || h.Get("X-RateLimit-Remaining") == "0" ||
			strings.Contains(strings.ToLower(msg), "rate limit")
	}
	return false
}

// asGitHubError makes *err, when there is one, a *GitHubError. It is deferred by
// each method that reads or writes something at GitHub.
func asGitHubError(err *error) {
	if *err != nil {
		*err = &GitHubError{*err}
	}
}

// Client is a read-only GitHub REST client: it only ever issues GET requests.
type Client struct {
	BaseURL string // defaults to https://api.github.com
	Token   string
	// TokenFunc, when set, wins over Token and is called for each request.
	TokenFunc func(context.Context) (string, error)
	HTTP      *http.Client // nil means a client with a 30s timeout; redirects are checked either way (see checkRedirect)
}

// PullRequest is the metadata of one pull request.
type PullRequest struct {
	Number                    int
	Title, Body               string
	BaseRef, BaseSHA, HeadSHA string
	Draft                     bool
	State                     string // "open" | "closed"
	Merged                    bool
	CreatedAt                 time.Time // when GitHub created the pull request
}

// BotComment is one inline review comment written by a review bot.
type BotComment struct {
	PR        int
	CommitSHA string // original_commit_id: the commit the bot reviewed
	Path      string
	Line      int    // original_line
	Title     string // first line of the body, without leading '#'
	URL       string
}

var defaultHTTP = &http.Client{Timeout: 30 * time.Second, CheckRedirect: checkRedirect}

// maxRedirects is the most redirects one request follows.
const maxRedirects = 3

// checkRedirect follows a redirect only to the scheme and host (compared in
// any letter case) of the request that started the chain, and at most
// maxRedirects times, so the token never reaches another host.
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > maxRedirects {
		return fmt.Errorf("review: github: redirect refused: more than %d redirects", maxRedirects)
	}
	first := via[0].URL
	if !strings.EqualFold(req.URL.Scheme, first.Scheme) || !strings.EqualFold(req.URL.Host, first.Host) {
		return errors.New("review: github: redirect to another host refused")
	}
	return nil
}

func (c Client) base() string {
	if c.BaseURL == "" {
		return defaultBaseURL
	}
	return strings.TrimRight(c.BaseURL, "/")
}

// httpClient returns the client requests go through: defaultHTTP, or a copy
// of c.HTTP whose redirects are checked by checkRedirect before its own
// CheckRedirect, if any.
func (c Client) httpClient() *http.Client {
	if c.HTTP == nil {
		return defaultHTTP
	}
	hc := *c.HTTP
	own := c.HTTP.CheckRedirect
	hc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if err := checkRedirect(req, via); err != nil {
			return err
		}
		if own != nil {
			return own(req, via)
		}
		return nil
	}
	return &hc
}

// maxSuccessBody is the most of a 2xx answer that is read.
const maxSuccessBody = 32 << 20

// maxErrRead is how much of an error body is read before masking and cutting.
const maxErrRead = 64 << 10

// minTokenPrefix is the shortest partial token stripped from the end of an
// error snippet.
const minTokenPrefix = 4

// errSnippet reads a bounded part of an error body, replaces every full
// occurrence of token with ***, cuts the result to maxErrBody bytes on a
// character boundary and strips a trailing partial token the cut left.
func errSnippet(r io.Reader, token string) string {
	raw, _ := io.ReadAll(io.LimitReader(r, maxErrRead))
	msg := string(raw)
	if token != "" {
		msg = strings.ReplaceAll(msg, token, "***")
	}
	msg = truncateBytes(msg, maxErrBody)
	for n := min(len(token)-1, len(msg)); n >= minTokenPrefix; n-- {
		if strings.HasSuffix(msg, token[:n]) {
			msg = msg[:len(msg)-n]
			break
		}
	}
	return msg
}

// sendGitHub sends one request, with body as JSON when not nil, through hc and
// returns the body and headers of a 2xx answer. The token comes from tokenFn
// when set, else from static. The error never contains the token.
func sendGitHub(ctx context.Context, hc *http.Client, static string, tokenFn func(context.Context) (string, error),
	method, rawURL string, body any) ([]byte, http.Header, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, nil, fmt.Errorf("review: github: encode request: %w", err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, rd)
	if err != nil {
		return nil, nil, fmt.Errorf("review: github: build request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	token := static
	if tokenFn != nil {
		if token, err = tokenFn(ctx); err != nil {
			return nil, nil, fmt.Errorf("review: github: token: %w", err)
		}
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := hc.Do(req)
	if err != nil {
		// *url.Error carries the URL and cause, never request headers.
		return nil, nil, &passingError{fmt.Errorf("review: github: %w", err)}
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg := errSnippet(resp.Body, token)
		switch resp.StatusCode {
		case http.StatusUnauthorized:
			return nil, nil, fmt.Errorf("%w: %s", ErrUnauthorized, msg)
		case http.StatusNotFound:
			return nil, nil, fmt.Errorf("%w: %s", ErrNotFound, msg)
		case http.StatusUnprocessableEntity:
			return nil, nil, fmt.Errorf("%w: %s", ErrUnprocessable, msg)
		}
		err := fmt.Errorf("review: github: status %d: %s", resp.StatusCode, msg)
		switch {
		case statusCanPass(resp.StatusCode, resp.Header, msg):
			err = &passingError{err}
		case resp.StatusCode == http.StatusForbidden:
			err = fmt.Errorf("%w: %s", ErrForbidden, msg)
		}
		return nil, nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSuccessBody))
	if err != nil {
		return nil, nil, &passingError{fmt.Errorf("review: github: read body: %w", err)}
	}
	return raw, resp.Header, nil
}

// get issues one GET to rawURL and returns the body and headers of a 2xx answer.
// The error never contains the token.
func (c Client) get(ctx context.Context, rawURL string) ([]byte, http.Header, error) {
	return sendGitHub(ctx, c.httpClient(), c.Token, c.TokenFunc, http.MethodGet, rawURL, nil)
}

// PullRequest fetches GET /repos/{owner}/{repo}/pulls/{number}.
func (c Client) PullRequest(ctx context.Context, t Target) (_ PullRequest, err error) {
	defer asGitHubError(&err)
	u := fmt.Sprintf("%s/repos/%s/%s/pulls/%d", c.base(),
		url.PathEscape(t.Owner), url.PathEscape(t.Repo), t.Number)
	body, _, err := c.get(ctx, u)
	if err != nil {
		return PullRequest{}, err
	}
	var raw struct {
		Number int     `json:"number"`
		Title  string  `json:"title"`
		Body   *string `json:"body"`
		Draft  bool    `json:"draft"`
		State  string  `json:"state"`
		Merged bool    `json:"merged"`
		// CreatedAt is GitHub's own timestamp, not one the author writes.
		CreatedAt time.Time `json:"created_at"`
		Base      struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"base"`
		Head struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return PullRequest{}, fmt.Errorf("review: github: decode pull request: %w", err)
	}
	pr := PullRequest{
		Number: raw.Number, Title: raw.Title, Draft: raw.Draft, State: raw.State, Merged: raw.Merged,
		BaseRef: raw.Base.Ref, BaseSHA: raw.Base.SHA, HeadSHA: raw.Head.SHA,
		CreatedAt: raw.CreatedAt.UTC(),
	}
	if raw.Body != nil {
		pr.Body = *raw.Body
	}
	return pr, nil
}

// file returns the content of the regular file dir/name at the commit sha, or
// nil when there is none (a symbolic link does not count, and dir may be
// something else than a directory, as in Prepare).
func (c Client) file(ctx context.Context, t Target, sha, dir, name string) (_ []byte, err error) {
	defer asGitHubError(&err)
	repo := fmt.Sprintf("%s/repos/%s/%s", c.base(), url.PathEscape(t.Owner), url.PathEscape(t.Repo))
	raw, _, err := c.get(ctx, fmt.Sprintf("%s/contents/%s?ref=%s", repo, url.PathEscape(dir), url.QueryEscape(sha)))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Listing the directory tells a symbolic link from a file, which asking
	// for the file itself does not.
	var entries []struct {
		Name string `json:"name"`
		Type string `json:"type"`
		SHA  string `json:"sha"`
	}
	if bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		return nil, nil // one object, not a listing: dir is not a directory
	}
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, fmt.Errorf("review: github: decode directory: %w", err)
	}
	for _, e := range entries {
		if e.Name != name || e.Type != "file" {
			continue
		}
		raw, _, err := c.get(ctx, repo+"/git/blobs/"+url.PathEscape(e.SHA))
		if err != nil {
			return nil, err
		}
		var blob struct {
			Content []byte `json:"content"` // base64, which encoding/json decodes, line breaks included
		}
		if err := json.Unmarshal(raw, &blob); err != nil {
			return nil, fmt.Errorf("review: github: decode file: %w", err)
		}
		return blob.Content, nil
	}
	return nil, nil
}

var (
	nextLinkRe = regexp.MustCompile(`<([^>]*)>\s*;\s*rel="?next"?`)
	prNumberRe = regexp.MustCompile(`/pulls/([0-9]+)$`)
)

// nextLink returns the rel="next" URL of a Link header, or "".
func nextLink(h http.Header) string {
	for _, v := range h.Values("Link") {
		for _, part := range strings.Split(v, ",") {
			if m := nextLinkRe.FindStringSubmatch(part); m != nil {
				return m[1]
			}
		}
	}
	return ""
}

// BotComments lists inline review comments of the repository written by login
// (compared exactly), newest first, created at or after since (omitted when zero).
func (c Client) BotComments(ctx context.Context, owner, repo, login string, since time.Time) ([]BotComment, error) {
	baseURL, err := url.Parse(c.base())
	if err != nil {
		return nil, fmt.Errorf("review: github: bad base url: %w", err)
	}
	q := url.Values{}
	q.Set("per_page", "100")
	q.Set("sort", "created")
	q.Set("direction", "desc")
	if !since.IsZero() {
		q.Set("since", since.UTC().Format(time.RFC3339))
	}
	next := fmt.Sprintf("%s/repos/%s/%s/pulls/comments?%s", c.base(),
		url.PathEscape(owner), url.PathEscape(repo), q.Encode())

	var out []BotComment
	for page := 0; next != ""; page++ {
		if page >= maxPages {
			return nil, fmt.Errorf("review: github: more than %d pages of comments", maxPages)
		}
		body, hdr, err := c.get(ctx, next)
		if err != nil {
			return nil, err
		}
		var items []struct {
			User struct {
				Login string `json:"login"`
			} `json:"user"`
			PullRequestURL   string `json:"pull_request_url"`
			OriginalCommitID string `json:"original_commit_id"`
			Path             string `json:"path"`
			OriginalLine     *int   `json:"original_line"`
			Body             string `json:"body"`
			HTMLURL          string `json:"html_url"`
		}
		if err := json.Unmarshal(body, &items); err != nil {
			return nil, fmt.Errorf("review: github: decode comments: %w", err)
		}
		for _, it := range items {
			if it.User.Login != login {
				continue
			}
			bc := BotComment{
				CommitSHA: it.OriginalCommitID,
				Path:      it.Path,
				Title:     commentTitle(it.Body),
				URL:       it.HTMLURL,
			}
			if m := prNumberRe.FindStringSubmatch(it.PullRequestURL); m != nil {
				bc.PR, _ = strconv.Atoi(m[1])
			}
			if it.OriginalLine != nil {
				bc.Line = *it.OriginalLine
			}
			out = append(out, bc)
		}

		next = nextLink(hdr)
		if next == "" {
			break
		}
		nu, err := url.Parse(next)
		if err != nil || nu.Scheme != baseURL.Scheme || nu.Host != baseURL.Host {
			return nil, errors.New("review: github: next page link points to a different host")
		}
	}
	return out, nil
}

// commentTitle returns the first non-empty line of body with leading '#'
// characters and surrounding spaces removed.
func commentTitle(body string) string {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		return strings.TrimSpace(strings.TrimLeft(line, "#"))
	}
	return ""
}
