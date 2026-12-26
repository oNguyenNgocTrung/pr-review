package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
	"unicode/utf8"
)

// ErrUnprocessable means GitHub answered 422, for example for an inline
// comment anchored on a line it does not accept.
var ErrUnprocessable = errors.New("review: github: unprocessable")

// Publisher writes Reviews to GitHub. All writes of the package live here;
// Client only reads.
type Publisher struct {
	BaseURL   string                                // defaults to https://api.github.com
	TokenFunc func(context.Context) (string, error) // a token that may write Reviews
	HTTP      *http.Client                          // nil means a client with a 30s timeout; redirects are checked either way (see checkRedirect)
}

// PostedReview is a Review as GitHub holds it. Author and AuthorType are
// its user's login and type ("Bot" for a GitHub App).
type PostedReview struct {
	ID         int64
	URL        string
	Body       string
	CommitSHA  string
	Author     string
	AuthorType string
	At         time.Time // when it was submitted
}

// ThreadComment is one inline review comment of a pull request, or one of its
// conversation (see ConversationComments), which has no ReviewID and no
// InReplyTo.
type ThreadComment struct {
	ID, ReviewID, InReplyTo int64 // InReplyTo is 0 on a top-level comment
	Author, Body            string
	At                      time.Time
	Up, Down                int    // 👍 and 👎 reactions on it
	AuthorType              string // "User" for a person, "Bot" for a GitHub App
}

func (p Publisher) client() Client {
	return Client{BaseURL: p.BaseURL, HTTP: p.HTTP}
}

func (p Publisher) repoURL(t Target, format string, args ...any) string {
	return fmt.Sprintf("%s/repos/%s/%s", p.client().base(),
		url.PathEscape(t.Owner), url.PathEscape(t.Repo)) + fmt.Sprintf(format, args...)
}

// truncateBytes cuts s to at most n bytes on a character boundary.
func truncateBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// CreateReview posts r as one COMMENT Review on t.SHA. A 422 answer returns an
// error wrapping ErrUnprocessable.
func (p Publisher) CreateReview(ctx context.Context, t Target, r Review) (_ PostedReview, err error) {
	defer asGitHubError(&err)
	type comment struct {
		Path string `json:"path"`
		Line int    `json:"line"`
		Side string `json:"side"`
		Body string `json:"body"`
	}
	comments := make([]comment, 0, len(r.Comments))
	for _, c := range r.Comments {
		comments = append(comments, comment{c.Path, c.Line, "RIGHT", c.Body})
	}
	body := struct {
		CommitID string    `json:"commit_id"`
		Event    string    `json:"event"`
		Body     string    `json:"body"`
		Comments []comment `json:"comments"`
	}{t.SHA, "COMMENT", r.Body, comments}
	raw, _, err := p.do(ctx, http.MethodPost, p.repoURL(t, "/pulls/%d/reviews", t.Number), body)
	if err != nil {
		return PostedReview{}, err
	}
	var item reviewJSON
	if err := json.Unmarshal(raw, &item); err != nil {
		return PostedReview{}, fmt.Errorf("review: github: decode review: %w", err)
	}
	return item.posted(), nil
}

type reviewJSON struct {
	ID       int64  `json:"id"`
	HTMLURL  string `json:"html_url"`
	Body     string `json:"body"`
	CommitID string `json:"commit_id"`
	// SubmittedAt is null on a Review that is not submitted yet.
	SubmittedAt time.Time `json:"submitted_at"`
	User        struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"user"`
}

func (r reviewJSON) posted() PostedReview {
	return PostedReview{ID: r.ID, URL: r.HTMLURL, Body: r.Body, CommitSHA: r.CommitID, Author: r.User.Login,
		AuthorType: r.User.Type, At: r.SubmittedAt.UTC()}
}

// Login returns the login of the user the token belongs to. A GitHub
// App's token has none.
func (p Publisher) Login(ctx context.Context) (_ string, err error) {
	defer asGitHubError(&err)
	raw, _, err := p.do(ctx, http.MethodGet, p.client().base()+"/user", nil)
	if err != nil {
		return "", err
	}
	var out struct {
		Login string `json:"login"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("review: github: decode user: %w", err)
	}
	if out.Login == "" {
		return "", errors.New("review: github: the token's user has no login")
	}
	return out.Login, nil
}

// Reviews lists every Review of the pull request.
func (p Publisher) Reviews(ctx context.Context, t Target) (_ []PostedReview, err error) {
	defer asGitHubError(&err)
	var out []PostedReview
	err = p.pages(ctx, p.repoURL(t, "/pulls/%d/reviews?per_page=100", t.Number), func(raw []byte) error {
		var items []reviewJSON
		if err := json.Unmarshal(raw, &items); err != nil {
			return fmt.Errorf("review: github: decode reviews: %w", err)
		}
		for _, it := range items {
			out = append(out, it.posted())
		}
		return nil
	})
	return out, err
}

// ReviewComments lists every inline review comment of the pull request.
func (p Publisher) ReviewComments(ctx context.Context, t Target) ([]ThreadComment, error) {
	return p.comments(ctx, p.repoURL(t, "/pulls/%d/comments?per_page=100", t.Number))
}

// ConversationComments lists every comment of the pull request's conversation:
// those that belong to no line and no Review.
func (p Publisher) ConversationComments(ctx context.Context, t Target) ([]ThreadComment, error) {
	return p.comments(ctx, p.repoURL(t, "/issues/%d/comments?per_page=100", t.Number))
}

func (p Publisher) comments(ctx context.Context, first string) (_ []ThreadComment, err error) {
	defer asGitHubError(&err)
	var out []ThreadComment
	err = p.pages(ctx, first, func(raw []byte) error {
		var items []struct {
			ID          int64 `json:"id"`
			ReviewID    int64 `json:"pull_request_review_id"`
			InReplyToID int64 `json:"in_reply_to_id"`
			User        struct {
				Login string `json:"login"`
				Type  string `json:"type"`
			} `json:"user"`
			Body      string    `json:"body"`
			CreatedAt time.Time `json:"created_at"`
			Reactions struct {
				Up   int `json:"+1"`
				Down int `json:"-1"`
			} `json:"reactions"`
		}
		if err := json.Unmarshal(raw, &items); err != nil {
			return fmt.Errorf("review: github: decode comments: %w", err)
		}
		for _, it := range items {
			out = append(out, ThreadComment{
				ID: it.ID, ReviewID: it.ReviewID, InReplyTo: it.InReplyToID,
				Author: it.User.Login, AuthorType: it.User.Type, Body: it.Body, At: it.CreatedAt.UTC(),
				Up: it.Reactions.Up, Down: it.Reactions.Down,
			})
		}
		return nil
	})
	return out, err
}

// ReplyToComment posts body in the thread that the inline review comment root
// starts.
func (p Publisher) ReplyToComment(ctx context.Context, t Target, root int64, body string) (err error) {
	defer asGitHubError(&err)
	_, _, err = p.do(ctx, http.MethodPost, p.repoURL(t, "/pulls/%d/comments/%d/replies", t.Number, root),
		map[string]string{"body": body})
	return err
}

// Permission returns the permission of login on t's repository, as GitHub sums
// it up: "admin", "write" (the maintain role too), "read" (the triage role too)
// or "none". GitHub answers only a token that has push access itself, others
// with an ErrForbidden.
func (p Publisher) Permission(ctx context.Context, t Target, login string) (_ string, err error) {
	defer asGitHubError(&err)
	raw, _, err := p.do(ctx, http.MethodGet, p.repoURL(t, "/collaborators/%s/permission", url.PathEscape(login)), nil)
	if err != nil {
		return "", err
	}
	var out struct {
		Permission string `json:"permission"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("review: github: decode permission: %w", err)
	}
	return out.Permission, nil
}

// pages GETs first and every rel="next" page after it, calling each with the
// body of a page. A next link to another host is refused.
func (p Publisher) pages(ctx context.Context, first string, each func([]byte) error) error {
	baseURL, err := url.Parse(p.client().base())
	if err != nil {
		return fmt.Errorf("review: github: bad base url: %w", err)
	}
	next := first
	for page := 0; next != ""; page++ {
		if page >= maxPages {
			return fmt.Errorf("review: github: more than %d pages", maxPages)
		}
		raw, hdr, err := p.do(ctx, http.MethodGet, next, nil)
		if err != nil {
			return err
		}
		if err := each(raw); err != nil {
			return err
		}
		next = nextLink(hdr)
		if next == "" {
			break
		}
		nu, err := url.Parse(next)
		if err != nil || nu.Scheme != baseURL.Scheme || nu.Host != baseURL.Host {
			return errors.New("review: github: next page link points to a different host")
		}
	}
	return nil
}

// do sends one request, with body as JSON when not nil, and returns the body
// and headers of a 2xx answer. Errors never contain the token.
func (p Publisher) do(ctx context.Context, method, rawURL string, body any) ([]byte, http.Header, error) {
	return sendGitHub(ctx, p.client().httpClient(), "", p.TokenFunc, method, rawURL, body)
}
