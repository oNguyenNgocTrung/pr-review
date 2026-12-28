package review

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// talk is a fake GitHub with what Previous reads. Its Reviews are 100, of second
// 1, and 300, of second 20; a comment is of the second that is its id (see at).
type talk struct {
	permission   string // of everybody
	status       int    // the answer to a read of a permission instead, when set
	rateLimited  bool   // with the header of a rate limit
	cut          bool   // the connection ends without an answer to that read
	asked        []string
	comments     []ThreadComment // inline
	conversation []ThreadComment
	read         int // reads of the conversation
}

func at(second int64) time.Time { return time.Date(2026, 1, 2, 0, 0, int(second), 0, time.UTC) }

func (g *talk) publisher(t *testing.T) Publisher {
	t.Helper()
	send := func(w http.ResponseWriter, cs []ThreadComment) {
		out := []any{}
		for _, c := range cs {
			out = append(out, map[string]any{"id": c.ID, "pull_request_review_id": c.ReviewID, "in_reply_to_id": c.InReplyTo, "body": c.Body,
				"created_at": at(c.ID), "user": map[string]any{"login": c.Author, "type": c.AuthorType}})
		}
		json.NewEncoder(w).Encode(out)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		login, isPermission := strings.CutPrefix(r.URL.Path, "/repos/acme/app/collaborators/")
		switch {
		case r.Method == "GET" && isPermission:
			g.asked = append(g.asked, strings.TrimSuffix(login, "/permission"))
			if g.cut {
				panic(http.ErrAbortHandler)
			}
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
			send(w, g.conversation)
		case r.Method == "GET" && r.URL.Path == "/repos/acme/app/pulls/7/comments":
			send(w, g.comments)
		case r.Method == "GET" && r.URL.Path == "/repos/acme/app/pulls/7/reviews":
			json.NewEncoder(w).Encode([]any{map[string]any{"id": 100, "submitted_at": at(1)}, map[string]any{"id": 300, "submitted_at": at(20)}})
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
// combination of severity, author, permission, form, place, and whether it is
// recorded, still there or edited has the outcome that the rules here give, or a reason why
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
		limited, cut     bool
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
		{name: "no answer", cut: true, fails: true},
	}
	for _, severity := range []string{"P0", "P1", "P2"} {
		for _, author := range []string{"person", "Bot", "own answer"} {
			for _, perm := range permissions {
				for _, form := range forms {
					for _, place := range []string{"thread", "conversation"} {
						for _, state := range []string{"new", "recorded", "edited", "deleted"} {
							name := strings.Join([]string{severity, author, perm.name, form.name, place, state}, "/")
							// Only what counted once is recorded: the right form, by a
							// person, on a P1 or a P2. An edited one had it before.
							wasRecorded := state != "new"
							if wasRecorded && (severity == "P0" || author != "person" || state == "recorded" && !form.is) {
								continue
							}
							inTalk := place == "conversation"
							if inTalk && author == "own answer" {
								continue // it answers in threads only
							}
							g := &talk{permission: perm.permission, status: perm.status, rateLimited: perm.limited, cut: perm.cut}
							f, root := raised("a", severity)
							d := discussion{reviews: map[int64]int{100: 1}, login: "me"}
							comment := ThreadComment{ID: 11, InReplyTo: 10, Author: "octocat", AuthorType: "User", Body: form.body}
							there := &d.comments
							if inTalk {
								comment.InReplyTo, comment.Body = 0, "> "+f.Title+"\n"+form.body
								there = &g.conversation
							} else {
								d.comments = []ThreadComment{root}
							}
							switch author {
							case "Bot":
								comment.AuthorType = "Bot"
							case "own answer":
								comment.Author, comment.Body = "me", form.body+"\n\n<!-- pr-review:answer reply=5 -->\n"
							}
							if state != "deleted" {
								*there = append(*there, comment)
							}
							if wasRecorded {
								text := comment.Body
								if state == "edited" {
									text += " once"
								}
								d.accepted = []AcceptedFinding{{Finding: f, Acceptance: Acceptance{Login: "octocat", Reason: "recorded", CommentID: 11,
									Conversation: inTalk, TextSHA256: textHash(text)}}}
							} else {
								d.open = []Finding{f}
							}

							open, got, err := g.publisher(t).decide(context.Background(), talkTarget, d)

							signed := form.is && author == "person" && state != "deleted"
							asks := signed && severity != "P0" && state != "recorded"
							if asks && perm.fails {
								var gitHub *GitHubError
								if !errors.As(err, &gitHub) || !gitHub.CanPass() || !errors.Is(err, ErrAccessUnknown) {
									t.Errorf("%s: error %v, want an ErrAccessUnknown that can pass", name, err)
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
							if (g.read != 0) != inTalk {
								t.Errorf("%s: %d reads of the conversation, which is read only for a Finding without a thread", name, g.read)
							}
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

// A Finding found again in a later Round than the one that found it fixed is a
// new one: what is written in the old thread, whenever, is not about it.
func TestDecideReadsNoThreadOfAFindingThatWasGone(t *testing.T) {
	f, root := raised("a", "P1")
	f.FirstRound = 3
	again := root
	again.ID, again.ReviewID = 21, 300
	for name, c := range map[string]struct {
		id       string
		reply    int64
		noThread bool // the second time it was found outside the diff
		accepted bool
	}{
		"before":                     {"a", 15, false, false},
		"before, no thread now":      {"a", 15, true, false},
		"after":                      {"a", 31, false, false},
		"after, no thread now":       {"a", 31, true, false},
		"another one that got an id": {"c2", 31, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			g := &talk{permission: "write"}
			f, root, again := f, root, again
			f.ID = c.id
			root.Body, again.Body = inlineBody(f), inlineBody(f)
			d := discussion{open: []Finding{f}, reviews: map[int64]int{100: 1, 300: 3}, login: "me", comments: []ThreadComment{root,
				{ID: c.reply, InReplyTo: 10, Author: "octocat", AuthorType: "User", Body: "Left as is: x", At: at(c.reply)}}}
			if !c.noThread {
				d.comments = append(d.comments, again)
			}
			_, got, err := g.publisher(t).decide(context.Background(), talkTarget, d)
			if err != nil || (len(got.Accepted) == 1) != c.accepted {
				t.Fatalf("%+v, %v; want accepted: %v", got, err, c.accepted)
			}
			var want []UnansweredThread
			if c.accepted {
				want = []UnansweredThread{{c.id, 10, c.reply}}
			}
			if !slices.Equal(got.Unanswered, want) {
				t.Errorf("unanswered = %+v, want %+v", got.Unanswered, want)
			}
		})
	}
}

// A Finding that Round 2 found fixed and raised again was open all the time. A
// comment on the pull request counts for it when it had no thread at that time,
// also when it was written before the last Review.
func TestPreviousReadsAQuoteFromBeforeTheFindingWasFoundAgain(t *testing.T) {
	f, root := raised("a", "P1")
	quote := "> " + f.Title + "\n\nLeft as is: fine"
	now := f
	thread := func(id, review int64) ThreadComment {
		c := root
		c.ID, c.ReviewID = id, review
		return c
	}
	for name, c := range map[string]struct {
		comment  int64
		threads  []ThreadComment
		first    RoundRecord
		accepted bool
		last     int // the number of the last Round, 2 when it is 0
	}{
		"no thread":                     {15, nil, RoundRecord{Open: []Finding{f}}, true, 0},
		"a thread since":                {15, []ThreadComment{thread(21, 300)}, RoundRecord{Open: []Finding{f}}, true, 0},
		"a thread since, written later": {30, []ThreadComment{thread(21, 300)}, RoundRecord{Open: []Finding{f}}, false, 0},
		"a thread then":                 {15, []ThreadComment{thread(2, 100)}, RoundRecord{Open: []Finding{f}}, false, 0},
		"a thread then, written later":  {30, []ThreadComment{thread(2, 100)}, RoundRecord{Open: []Finding{f}}, true, 0},
		"its acceptance was deleted":    {15, nil, RoundRecord{Accepted: []AcceptedFinding{{Finding: f}}}, true, 0},
		"it was gone in between":        {15, nil, RoundRecord{}, false, 0},
		"the Round before is unknown":   {15, nil, RoundRecord{Open: []Finding{f}}, false, 3},
		"before the Finding was raised": {1, nil, RoundRecord{Open: []Finding{f}}, false, 0},
	} {
		last := cmp.Or(c.last, 2)
		now.FirstRound = last
		g := &talk{permission: "write", comments: c.threads, conversation: []ThreadComment{{ID: c.comment, Author: "octocat", AuthorType: "User", Body: quote}}}
		got, err := g.publisher(t).Previous(context.Background(), talkTarget, "me", []PostedRound{
			{ReviewID: 100, Round: 1, Record: c.first}, {ReviewID: 300, Round: last, Record: RoundRecord{Open: []Finding{now}}}})
		if err != nil || (len(got.Decisions.Accepted) == 1) != c.accepted {
			t.Errorf("%s: %+v, %v; want accepted: %v", name, got.Decisions, err, c.accepted)
		}
	}
}

// The ids of a thread's comments and of those of the conversation are not of one
// series: the time says which is newer.
func TestDecideNewestOfBothPlaces(t *testing.T) {
	f, root := raised("a", "P1")
	f.FirstRound = 3
	g := &talk{permission: "write", conversation: []ThreadComment{{ID: 40, Author: "octocat", AuthorType: "User", Body: "> " + f.Title + "\n\nLeft as is: newer"}}}
	_, got, err := g.publisher(t).decide(context.Background(), talkTarget, discussion{open: []Finding{f}, reviews: map[int64]int{100: 1, 300: 3}, login: "me",
		comments: []ThreadComment{root, {ID: 900, InReplyTo: 10, Author: "octocat", AuthorType: "User", Body: "Left as is: older", At: at(31)}}})
	if err != nil || len(got.Accepted) != 1 || got.Accepted[0].Acceptance.Reason != "newer" {
		t.Errorf("%+v, %v; want it accepted for the newer reason", got, err)
	}
}

// A recorded acceptance is that of its own Finding, not of an open one with the
// same id.
func TestDecideRecordedForAnotherFinding(t *testing.T) {
	f, root := raised("c2", "P1")
	accepted := AcceptedFinding{Finding: f, Acceptance: Acceptance{Login: "octocat", Reason: "known", CommentID: 11, TextSHA256: textHash("Left as is: known")}}
	other := f
	other.Title, other.FirstRound = "Another", 3
	d := discussion{open: []Finding{other}, accepted: []AcceptedFinding{accepted}, reviews: map[int64]int{100: 1, 300: 3}, login: "me",
		comments: []ThreadComment{root, {ID: 11, InReplyTo: 10, Author: "octocat", AuthorType: "User", Body: "Left as is: known", At: at(11)}}}
	open, got, err := (&talk{}).publisher(t).decide(context.Background(), talkTarget, d)
	if err != nil || len(open) != 1 || open[0].Title != "Another" || len(got.Accepted) != 1 {
		t.Errorf("open %+v, %+v, %v; want the other one open", open, got, err)
	}
}

// A comment on the pull request stays there when the Finding it quotes is gone.
// It says nothing about one that a later Round raises with the same title.
func TestPreviousPassesOverAnOlderQuote(t *testing.T) {
	const quote = "> 1. **P1** Unchecked error (`app/z.rb:9`, outside the diff)\n\nLeft as is: a placeholder"
	later := Finding{ID: "unchecked-error", Severity: "P1", Title: "Unchecked error", Path: "app/z.rb", Line: 9, FirstRound: 3}
	for name, c := range map[string]struct {
		id       int64 // of the comment, and its second
		review   int64
		accepted int
	}{"older": {15, 300, 0}, "newer": {30, 300, 1}, "a Review that GitHub does not list": {30, 301, 0}} {
		g := &talk{permission: "write", conversation: []ThreadComment{{ID: c.id, Author: "octocat", AuthorType: "User", Body: quote}}}
		got, err := g.publisher(t).Previous(context.Background(), talkTarget, "me", []PostedRound{
			{ReviewID: c.review, Round: 3, Record: RoundRecord{Open: []Finding{later}}}, {ReviewID: 100, Round: 1}})
		if err != nil || len(got.Decisions.Accepted) != c.accepted || len(got.Prior) != 1-c.accepted {
			t.Errorf("%s: %+v, %v; want %d accepted", name, got, err, c.accepted)
		}
	}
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
		"another file":                  {"> 1. **P1** Wrong page for @octocat & <b> (`app/z.rb:1`)\n" + sign, "[]"},
		"another line of the file":      {"> 1. **P1** Wrong page for @octocat & <b> (`app/a.rb:9`)\n" + sign, "[page]"},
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
		_, got, err := g.publisher(t).decide(context.Background(), talkTarget, discussion{open: fs[:1], reviews: map[int64]int{100: 1}, login: "me"})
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

// A quote names a file as the Review shows it: with the characters that are not
// seen written out, or as the Reviews before that did.
func TestDecideQuotedNameWithHiddenCharacters(t *testing.T) {
	first := Finding{ID: "first", Severity: "P1", Title: "Twice the\u202e same", Path: "app/\u202ea`\x1b\n.rb", Line: 2, FirstRound: 1}
	second := first
	second.ID, second.Line = "second", 12
	body := Render(RenderInput{Target: talkTarget, Round: 1, Open: []Finding{first, second}}).Body
	_, line, _ := strings.Cut(body, "\n2. ")
	line, _, _ = strings.Cut(line, "\n")
	for name, quote := range map[string]string{
		"as it is shown": "2. " + line,
		"as it was":      "2. **P1** Twice the\u202e same (`app/\u202ea' .rb:12`, outside the diff)",
	} {
		g := &talk{permission: "write", conversation: []ThreadComment{{ID: 50, Author: "octocat", AuthorType: "User", Body: "> " + quote + "\n\nLeft as is: a placeholder"}}}
		_, got, err := g.publisher(t).decide(context.Background(), talkTarget, discussion{open: []Finding{first, second}, reviews: map[int64]int{100: 1}, login: "me"})
		if err != nil || len(got.Accepted) != 1 || got.Accepted[0].ID != "second" {
			t.Errorf("%s: %q: accepted %+v, %v; want the second", name, quote, got.Accepted, err)
		}
	}
	other := Finding{ID: "other", Severity: "P1", Title: first.Title, Path: "app/z.rb", Line: 12, FirstRound: 1}
	if q := quotes("> 2. " + line); q[0].shows(other) {
		t.Error("the line shows a Finding of another file")
	}
}
