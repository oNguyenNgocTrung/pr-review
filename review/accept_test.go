package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// talk is a fake GitHub with what decide reads and PostAnswers writes.
type talk struct {
	permission   string // of everybody
	status       int    // the answer to a read of a permission instead, when set
	rateLimited  bool   // with the header of a rate limit
	asked        []string
	conversation []ThreadComment
	read         int // reads of the conversation
}

func (g *talk) publisher(t *testing.T) Publisher {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		login, isPermission := strings.CutPrefix(r.URL.Path, "/repos/acme/app/collaborators/")
		switch {
		case r.Method == "GET" && isPermission:
			g.asked = append(g.asked, strings.TrimSuffix(login, "/permission"))
			if g.rateLimited {
				w.Header().Set("X-RateLimit-Remaining", "0")
			}
			if g.status != 0 {
				w.WriteHeader(g.status)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"permission": g.permission, "role_name": "custom"})
		case r.Method == "GET" && r.URL.Path == "/repos/acme/app/issues/7/comments":
			g.read++
			out := []any{}
			for _, c := range g.conversation {
				out = append(out, map[string]any{"id": c.ID, "body": c.Body, "user": map[string]any{"login": c.Author, "type": c.AuthorType}})
			}
			json.NewEncoder(w).Encode(out)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
	}))
	t.Cleanup(srv.Close)
	return Publisher{BaseURL: srv.URL, TokenFunc: pubTokenFunc}
}

var talkTarget = Target{Owner: "acme", Repo: "app", Number: 7, SHA: lpSHA1}

// raised is a Finding of Round 1 and its inline comment, which has the id 10,
// in the Review 100.
func raised(id, severity string) (Finding, ThreadComment) {
	f := rf(id, severity, "app/a.rb", 1)
	f.FirstRound = 1
	return f, ThreadComment{ID: 10, ReviewID: 100, Author: "me", AuthorType: "User", Body: inlineBody(f)}
}

// TestDecideCombinations is the table of whether an acceptance counts: each
// combination of severity, author, permission, form, and whether it is recorded,
// still there or edited has the outcome that the rules here give, or a reason why
// it cannot happen.
func TestDecideCombinations(t *testing.T) {
	forms := []struct {
		name, body string
		is         bool
	}{
		{"right", "Left as is: by design", true},
		{"other letter case", "\r\n \r\nLEFT AS IS: by design", true},
		{"reason below", "left as is:\r\n\r\nby design", true},
		{"no reason", "Left as is:  \n", false},
		{"quoted", "> Left as is: by design", false},
		{"below other text", "Hm.\nLeft as is: by design", false},
	}
	permissions := []struct {
		name, permission string
		status           int
		limited          bool
		why              Refusal
		fails            bool
	}{
		{name: "admin", permission: "admin"},
		{name: "write", permission: "write"},
		{name: "read", permission: "read", why: RefusedNoWrite},
		{name: "none", permission: "none", why: RefusedNoWrite},
		{name: "403", status: 403, why: RefusedUnconfirmed},
		{name: "404", status: 404, why: RefusedUnconfirmed},
		{name: "rate limit", status: 403, limited: true, fails: true},
		{name: "502", status: 502, fails: true},
	}
	for _, severity := range []string{"P0", "P1", "P2"} {
		for _, author := range []string{"person", "Bot", "own answer"} {
			for _, perm := range permissions {
				for _, form := range forms {
					for _, state := range []string{"new", "recorded", "edited", "deleted"} {
						name := strings.Join([]string{severity, author, perm.name, form.name, state}, "/")
						// Only what counted once is recorded: the right form, by a
						// person, on a P1 or a P2. An edited one had it before.
						wasRecorded := state != "new"
						if wasRecorded && (severity == "P0" || author != "person" || state == "recorded" && !form.is) {
							continue
						}
						g := &talk{permission: perm.permission, status: perm.status, rateLimited: perm.limited}
						f, root := raised("a", severity)
						reply := ThreadComment{ID: 11, InReplyTo: 10, Author: "octocat", AuthorType: "User", Body: form.body}
						switch author {
						case "Bot":
							reply.AuthorType = "Bot"
						case "own answer":
							reply.Author, reply.Body = "me", form.body+"\n\n<!-- pr-review:answer reply=5 -->\n"
						}
						d := discussion{reviews: map[int64]int{100: 1}, comments: []ThreadComment{root}, login: "me"}
						if state != "deleted" {
							d.comments = append(d.comments, reply)
						}
						if wasRecorded {
							text := form.body
							if state == "edited" {
								text += " once"
							}
							d.accepted = []AcceptedFinding{{Finding: f, Acceptance: Acceptance{Login: "octocat", Reason: "recorded", CommentID: 11, TextSHA256: textHash(text)}}}
						} else {
							d.open = []Finding{f}
						}

						open, got, err := g.publisher(t).decide(context.Background(), talkTarget, d)

						signed := form.is && author == "person" && state != "deleted"
						asks := signed && severity != "P0" && state != "recorded"
						var gitHub *GitHubError
						if fails := asks && perm.fails; fails {
							if !errors.As(err, &gitHub) || !gitHub.CanPass() {
								t.Errorf("%s: error %v, want one that can pass", name, err)
							}
							continue
						}
						if err != nil {
							t.Errorf("%s: %v", name, err)
							continue
						}
						outcome := "open"
						switch {
						case len(got.Accepted) == 1 && len(open) == 0 && len(got.Refused) == 0:
							outcome = "accepted: " + got.Accepted[0].Acceptance.Reason
						case len(open) != 1 || open[0].FirstRound != 1 || len(got.Accepted) != 0:
							outcome = fmt.Sprintf("%+v, open %+v", got, open)
						case len(got.Refused) == 1:
							outcome = "refused: " + string(got.Refused[0].Why)
						}
						want := "open"
						switch {
						case !signed:
						case severity == "P0":
							want = "refused: severity"
						case state == "recorded":
							want = "accepted: recorded"
						case perm.why != "":
							want = "refused: " + string(perm.why)
						default:
							want = "accepted: by design"
						}
						if outcome != want || (len(g.asked) == 1) != asks {
							t.Errorf("%s: %s, asked about %v; want %s, asked %v", name, outcome, g.asked, want, asks)
						}
						if g.read != 0 {
							t.Errorf("%s: read the conversation, though the Finding has a thread", name)
						}
					}
				}
			}
		}
	}
}

func TestParseAcceptance(t *testing.T) {
	for body, want := range map[string]string{
		"Left as is: x":                 "x",
		"Left as is: x\n\nand y":        "x\n\nand y",
		"Left as is: x <!-- hidden -->": "x",
		"Left as is: <!-- hidden -->":   "",
		"Left as is: \u200b":            "",
		"Left as is":                    "",
		"Left as is, please":            "",
		"**Left as is:** x":             "",
		"Not left as is: x":             "",
		"":                              "",
		"Left as is: " + strings.Repeat("é", 3000): strings.Repeat("é", maxReplyChars),
	} {
		if got, ok := ParseAcceptance(body); ok != (want != "") || ok && got != want {
			t.Errorf("%.40q: %.40q, %v; want %.40q", body, got, ok, want)
		}
	}
}

// The newest acceptance that counts gives the name and the reason, whatever is
// written after it, and each person is asked about once.
func TestDecideNewestThatCounts(t *testing.T) {
	g := &talk{permission: "write"}
	f, root := raised("a", "P1")
	other := f
	other.ID = "b"
	otherRoot := root
	otherRoot.ID, otherRoot.Body = 20, inlineBody(other)
	say := func(id, to int64, login, kind, body string) ThreadComment {
		return ThreadComment{ID: id, InReplyTo: to, Author: login, AuthorType: kind, Body: body}
	}
	d := discussion{open: []Finding{f, other}, reviews: map[int64]int{100: 1}, login: "me", comments: []ThreadComment{root, otherRoot,
		say(31, 10, "octocat", "User", "Left as is: first"),
		say(32, 10, "octocat", "User", "Left as is: second"),
		say(33, 10, "helper[bot]", "Bot", "Left as is: I agree"),
		say(34, 10, "octocat", "User", "Never mind the typo."),
		say(35, 20, "OctoCat", "User", "Left as is: this one too"),
	}}
	for i := range 12 { // more than a recheck reads
		d.comments = append(d.comments, say(int64(40+i), 10, "octocat", "User", "chat"))
	}
	_, got, err := g.publisher(t).decide(context.Background(), talkTarget, d)
	if err != nil || len(got.Accepted) != 2 || got.Accepted[0].Acceptance.Reason != "second" || got.Accepted[1].Acceptance.Reason != "this one too" {
		t.Fatalf("%+v, %v; want both accepted, the first for the second reason", got, err)
	}
	wantEq(t, "asked", g.asked, []string{"octocat"})
	if want := []UnansweredThread{{"a", 10, 51}, {"b", 20, 35}}; !slices.Equal(got.Unanswered, want) {
		t.Errorf("unanswered = %+v, want %+v", got.Unanswered, want)
	}
}

// What was said about a Finding that was fixed does not hold for the same one
// found again later, which has a thread of its own.
func TestDecideReadsTheThreadOfTheFindingsOwnRound(t *testing.T) {
	g := &talk{permission: "write"}
	f, root := raised("a", "P1")
	f.FirstRound = 3
	again := root
	again.ID, again.ReviewID = 20, 300
	d := discussion{open: []Finding{f}, reviews: map[int64]int{100: 1, 300: 3}, login: "me", comments: []ThreadComment{root, again,
		{ID: 31, InReplyTo: 10, Author: "octocat", AuthorType: "User", Body: "Left as is: x"}}}
	// The second time it was found outside the diff, so it has no thread now.
	noThread := d
	noThread.comments = []ThreadComment{d.comments[0], d.comments[2]}
	for _, d := range []discussion{d, noThread} {
		open, got, err := g.publisher(t).decide(context.Background(), talkTarget, d)
		if err != nil || len(open) != 1 || len(got.Unanswered) != 0 || len(g.asked) != 0 {
			t.Errorf("%+v, %v, asked about %v; want it open, as the reply is in an older thread", got, err, g.asked)
		}
	}
	wantEq(t, "reads of the conversation", g.read, 1)
}

// Findings outside the diff are accepted in the pull request's conversation, by
// a quote of their line in the Review.
func TestDecideInTheConversation(t *testing.T) {
	alone := func(id, title string, line int) Finding {
		return Finding{ID: id, Severity: "P1", Title: title, Path: "app/a.rb", Line: line, FirstRound: 1}
	}
	long := "Long " + strings.Repeat("title ", 60)
	inThread, root := raised("threaded", "P1")
	inThread.Title = "Has a thread"
	fs := []Finding{alone("page", "Wrong `page` for @octocat & <b>", 1), alone("same-1", "Twice the same", 2), alone("same-12", "Twice the same", 12),
		alone("long", long, 5), inThread}
	line := func(i int) string { // as the Review shows it
		return fmt.Sprintf("> %d. **P1** %s (%s, outside the diff)\n", i+1, shortTitle(fs[i].Title), location(fs[i].Path, fs[i].Line))
	}
	const sign = "\nLeft as is: ok\n"
	for name, c := range map[string]struct {
		body string
		want string // the ids accepted
	}{
		"one quote":                     {line(0) + sign, "[page]"},
		"title typed, other case":       {"> wrong page  for @octocat & <B>" + sign, "[page]"},
		"several, each with its own":    {line(0) + sign + "\n" + line(3) + sign, "[page long]"},
		"a shortened title":             {line(3) + sign, "[long]"},
		"fits two, the place decides":   {line(1) + sign, "[same-1]"},
		"the place is the whole number": {line(2) + sign, "[same-12]"},
		"fits two, no place":            {"> Twice the same\n" + sign, "[]"},
		"two in one quote":              {line(0) + line(3) + sign, "[]"},
		"a piece of a word":             {"> Wrong page for @octocats & <b>s\n" + sign, "[]"},
		"no quote":                      {"Wrong page\n" + sign, "[]"},
		"sign alone":                    {sign, "[]"},
		"text before the sign":          {line(0) + "\nHm.\n" + sign, "[]"},
		"sign quoted too":               {line(0) + "> Left as is: ok\n", "[]"},
		"no reason":                     {line(0) + "\nLeft as is:\n", "[]"},
		"in a code block":               {"```\n" + line(0) + "```\n" + sign, "[]"},
		"one with a thread":             {line(4) + sign, "[]"},
		"reason ends at the next quote": {line(0) + "\nLeft as is:\n" + line(3) + sign, "[long]"},
		"Windows line ends, no gap":     {strings.ReplaceAll(line(0)+"Left as is: ok\n", "\n", "\r\n"), "[page]"},
	} {
		t.Run(name, func(t *testing.T) {
			g := &talk{permission: "write", conversation: []ThreadComment{{ID: 50, Author: "octocat", AuthorType: "User", Body: c.body}}}
			d := discussion{open: fs, reviews: map[int64]int{100: 1}, comments: []ThreadComment{root}, login: "me"}
			open, got, err := g.publisher(t).decide(context.Background(), talkTarget, d)
			if err != nil {
				t.Fatal(err)
			}
			ids := []string{}
			for _, a := range got.Accepted {
				ids = append(ids, a.ID)
			}
			wantEq(t, "accepted", ids, c.want)
			if len(got.Unanswered) != 0 {
				t.Errorf("unanswered = %+v, want none: there is no thread", got.Unanswered)
			}
			// It stays without a question while the comment is the same.
			g.asked, d.open, d.accepted = nil, open, got.Accepted
			_, again, err := g.publisher(t).decide(context.Background(), talkTarget, d)
			if err != nil || len(again.Accepted) != len(got.Accepted) || len(g.asked) != 0 {
				t.Errorf("again: %d accepted, asked about %v, %v", len(again.Accepted), g.asked, err)
			}
		})
	}
	t.Run("a Bot", func(t *testing.T) {
		g := &talk{permission: "write", conversation: []ThreadComment{{ID: 50, Author: "x[bot]", AuthorType: "Bot", Body: line(0) + sign}}}
		_, got, err := g.publisher(t).decide(context.Background(), talkTarget, discussion{open: fs[:1], login: "me"})
		if err != nil || len(got.Accepted)+len(got.Refused)+len(g.asked) != 0 {
			t.Errorf("%+v, %v", got, err)
		}
	})
}

// Who may forge the marker of an answer: nobody but the token's user and Bots,
// whose comments it hides from a recheck, and only as the end of the comment.
func TestAnswerMarkerIsTrustedFromTheReviewerOnly(t *testing.T) {
	const marker = "<!-- pr-review:answer reply=99 -->"
	for name, c := range map[string]struct {
		login, kind, body string
		own               bool
	}{
		"token's user":          {"ME", "User", "**Round 2: fixed.** x\n\n" + marker + "\n", true},
		"Bot":                   {"app[bot]", "Bot", "x\n" + marker, true},
		"stranger":              {"stranger", "User", "x\n" + marker, false},
		"copied into a reply":   {"me", "User", "You wrote " + marker + " here", false},
		"a number out of range": {"me", "User", "x <!-- pr-review:answer reply=99999999999999999999 -->", false},
	} {
		reply := ThreadComment{ID: 11, InReplyTo: 10, Author: c.login, AuthorType: c.kind, Body: c.body}
		if got := len(withoutAnswers([]ThreadComment{reply}, "me")) == 0; got != c.own {
			t.Errorf("%s: taken for an answer: %v, want %v", name, got, c.own)
		}
	}
	noLogin := ThreadComment{AuthorType: "User", Body: marker} // a deleted account, read by a GitHub App
	if len(withoutAnswers([]ThreadComment{noLogin}, "")) == 0 {
		t.Error("a comment without a login is taken for an answer")
	}
}
