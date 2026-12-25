package review

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	lpSHA1 = "1111111111111111111111111111111111111111"
	lpSHA2 = "2222222222222222222222222222222222222222"
)

// lpGitHub is a fake GitHub holding pull request o/r#7.
type lpGitHub struct {
	head, base, state string
	reviews           []map[string]any
	comments          []map[string]any
	posts             []map[string]any
	refuseInline      bool              // 422 for a Review with inline comments
	failPost          bool              // 500 for every Review
	baseSHA           string            // default lpSHA2
	config            map[string]string // .github/pr-review.yml by base commit
	folder            string            // answer the read of .github with this; default a listing with the file
	folderStatus      int               // and with this status, when set
	blob              string            // answer the read of the file with this
	blobStatus        int               // and with this status, when set
}

func newLocalPoster(t *testing.T) (*lpGitHub, LocalPoster) {
	t.Helper()
	g := &lpGitHub{head: lpSHA1, base: "main", state: "open", baseSHA: lpSHA2}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		send := func(v any) { json.NewEncoder(w).Encode(v) }
		switch r.Method + " " + r.URL.Path {
		case "GET /user":
			send(map[string]any{"login": "me"})
		case "GET /repos/o/r/pulls/7":
			send(map[string]any{"number": 7, "state": g.state, "base": map[string]any{"ref": g.base, "sha": g.baseSHA},
				"head": map[string]any{"sha": g.head}})
		case "GET /repos/o/r/contents/.github":
			if g.folderStatus != 0 {
				w.WriteHeader(g.folderStatus)
				return
			}
			if g.folder != "" {
				io.WriteString(w, g.folder)
				return
			}
			send([]map[string]any{{"name": "pr-review.md", "type": "file", "sha": "other"},
				{"name": "pr-review.yml", "type": "file", "sha": r.URL.Query().Get("ref")}})
		case "GET /repos/o/r/git/blobs/" + g.baseSHA:
			if g.blobStatus != 0 {
				w.WriteHeader(g.blobStatus)
				return
			}
			if g.blob != "" {
				io.WriteString(w, g.blob)
				return
			}
			send(map[string]any{"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(g.config[g.baseSHA])) + "\n"})
		case "GET /repos/o/r/pulls/7/reviews":
			send(g.reviews)
		case "GET /repos/o/r/pulls/7/comments":
			send(g.comments)
		case "POST /repos/o/r/pulls/7/reviews":
			var b map[string]any
			json.NewDecoder(r.Body).Decode(&b)
			g.posts = append(g.posts, b)
			if g.failPost {
				w.WriteHeader(500)
				return
			}
			if g.refuseInline && len(b["comments"].([]any)) > 0 {
				w.WriteHeader(422)
				return
			}
			g.review("me", "User", b["body"].(string), b["commit_id"].(string))
			send(g.reviews[len(g.reviews)-1])
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return g, LocalPoster{OutDir: t.TempDir(), Pub: Publisher{BaseURL: srv.URL, TokenFunc: pubTokenFunc}}
}

func (g *lpGitHub) review(login, typ, body, sha string) {
	id := len(g.reviews) + 1
	g.reviews = append(g.reviews, map[string]any{"id": id, "html_url": fmt.Sprintf("https://x/r/%d", id), "body": body,
		"commit_id": sha, "user": map[string]any{"login": login, "type": typ}})
}

func lpTarget(sha string) Target { return Target{Owner: "o", Repo: "r", Number: 7, SHA: sha} }

// lpResult writes, as Replay does, a result of Round n with one open P2.
func lpResult(t *testing.T, p LocalPoster, sha string, n int, id string) ReplayResult {
	t.Helper()
	f := Finding{ID: id, Severity: "P2", Title: "Title " + id, Path: "a.go", Line: 3, Problem: "problem text"}
	res := ReplayResult{Target: lpTarget(sha), BaseRef: "main", Open: []Finding{f}, Score: 4, GateOpen: true, BaseSHA: lpSHA2,
		Language: ReviewLanguage{Used: "English", Setting: AutoLanguage, Source: LanguageUnset}}
	res.Review = Render(RenderInput{Target: res.Target, Round: n, Open: res.Open, Anchors: Anchors{"a.go": {3: true}}})
	if err := writeReview(p.OutDir, res.Target.Key(n), &res); err != nil {
		t.Fatal(err)
	}
	ctxDir := filepath.Join(p.OutDir, res.Target.Key(n)+".context")
	if err := os.MkdirAll(ctxDir, 0o755); err != nil {
		t.Fatal(err)
	}
	doc := `{"files":[{"path":"logo.png","kind":"binary"},{"path":"a.go"}]}`
	if err := os.WriteFile(filepath.Join(ctxDir, "pr.json"), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	return res
}

func lpPlan(t *testing.T, p LocalPoster, sha string) PostPlan {
	t.Helper()
	plan, err := p.Plan(context.Background(), lpTarget(sha))
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestLocalPostSavedResultThenNothing(t *testing.T) {
	g, p := newLocalPoster(t)
	lpResult(t, p, lpSHA1, 1, "one")
	plan := lpPlan(t, p, lpSHA1)
	wantEq(t, "round", plan.Round, 1)
	wantEq(t, "login", plan.Login, "me")
	saved, err := p.Saved(plan, false)
	if err != nil || saved == nil {
		t.Fatalf("Saved = %v, %v", saved, err)
	}
	rv, err := p.Post(context.Background(), plan, *saved, false)
	if err != nil {
		t.Fatal(err)
	}
	wantEq(t, "url", rv.URL, "https://x/r/1")
	wantEq(t, "posts", len(g.posts), 1)
	wantEq(t, "commit", g.posts[0]["commit_id"], lpSHA1)
	wantEq(t, "event", g.posts[0]["event"], "COMMENT")
	wantEq(t, "inline", len(g.posts[0]["comments"].([]any)), 1)

	// The same plan again (a second command at the same time) posts nothing.
	if _, err := p.Post(context.Background(), plan, *saved, false); err != nil {
		t.Fatal(err)
	}
	wantEq(t, "posts", len(g.posts), 1)
	if again := lpPlan(t, p, lpSHA1); again.Posted == nil || again.Posted.URL != rv.URL {
		t.Errorf("Posted = %+v, want %s", again.Posted, rv.URL)
	}
}

func TestLocalPostNextRoundCarriesFindingsAndReplies(t *testing.T) {
	g, p := newLocalPoster(t)
	res := lpResult(t, p, lpSHA1, 1, "one")
	if _, err := p.Post(context.Background(), lpPlan(t, p, lpSHA1), res, false); err != nil {
		t.Fatal(err)
	}
	g.comments = []map[string]any{
		{"id": 10, "pull_request_review_id": 1, "user": map[string]any{"login": "me"}, "body": "x <!-- pr-review:finding id=one -->"},
		{"id": 11, "in_reply_to_id": 10, "user": map[string]any{"login": "dev"}, "body": "on purpose"},
	}
	g.head = lpSHA2
	plan := lpPlan(t, p, lpSHA2)
	wantEq(t, "round", plan.Round, 2)
	wantEq(t, "warnings", len(plan.Warnings), 0)
	if len(plan.Prior) != 1 || plan.Prior[0].ID != "one" || plan.Prior[0].FirstRound != 1 ||
		len(plan.Prior[0].Replies) != 1 || plan.Prior[0].Replies[0].Body != "on purpose" {
		t.Fatalf("Prior = %+v", plan.Prior)
	}
	// A Round 2 result run without the previous Finding is not reused, even
	// when it found the same problem again.
	res = lpResult(t, p, lpSHA2, 2, "one")
	if saved, err := p.Saved(plan, false); err != nil || saved != nil {
		t.Errorf("Saved = %v, %v; want nil", saved, err)
	}
	res.PriorIDs = []string{"one"}
	if err := writeReview(p.OutDir, res.Target.Key(2), &res); err != nil {
		t.Fatal(err)
	}
	if saved, err := p.Saved(plan, false); err != nil || saved == nil {
		t.Errorf("Saved = %v, %v; want the result", saved, err)
	}
	plan.Withdrawn = []Settled{{ID: "gone"}}
	if saved, err := p.Saved(plan, false); err != nil || saved != nil {
		t.Errorf("run without a withdrawn Finding: Saved = %v, %v; want nil", saved, err)
	}
}

func TestLocalPostSavedForbiddenIsNotReused(t *testing.T) {
	_, p := newLocalPoster(t)
	res := lpResult(t, p, lpSHA1, 1, "one")
	res.Forbidden = []string{"Bash"}
	if err := writeReview(p.OutDir, res.Target.Key(1), &res); err != nil {
		t.Fatal(err)
	}
	if saved, err := p.Saved(lpPlan(t, p, lpSHA1), false); err != nil || saved != nil {
		t.Errorf("Saved = %v, %v; want nil", saved, err)
	}
}

func TestLocalPostFoldsWithoutContext(t *testing.T) {
	g, p := newLocalPoster(t)
	g.refuseInline = true
	var warned []string
	p.Warn = func(s string) { warned = append(warned, s) }
	res := lpResult(t, p, lpSHA1, 1, "one")
	os.RemoveAll(filepath.Join(p.OutDir, res.Target.Key(1)+".context"))
	if _, err := p.Post(context.Background(), lpPlan(t, p, lpSHA1), res, false); err != nil {
		t.Fatal(err)
	}
	wantEq(t, "posts", len(g.posts), 2)
	wantEq(t, "warnings", len(warned), 1)
}

func TestLocalPostLeftoverRecordIsNotSomeoneElses(t *testing.T) {
	g, p := newLocalPoster(t)
	g.failPost = true
	res := lpResult(t, p, lpSHA1, 1, "one")
	if _, err := p.Post(context.Background(), lpPlan(t, p, lpSHA1), res, false); err == nil {
		t.Fatal("want an error")
	}
	g.review("app[bot]", "Bot", res.Review.Body, lpSHA1)
	g.head = lpSHA2
	plan := lpPlan(t, p, lpSHA2)
	wantEq(t, "prior", len(plan.Prior), 0)
	wantEq(t, "warnings", len(plan.Warnings), 1)
}

func TestLocalPostHasRecords(t *testing.T) {
	_, p := newLocalPoster(t)
	res := lpResult(t, p, lpSHA1, 1, "one")
	if p.HasRecords(lpTarget(lpSHA2)) {
		t.Error("HasRecords before any post")
	}
	if _, err := p.Post(context.Background(), lpPlan(t, p, lpSHA1), res, false); err != nil {
		t.Fatal(err)
	}
	other := lpTarget(lpSHA2)
	other.Number = 8
	if !p.HasRecords(lpTarget(lpSHA2)) || p.HasRecords(other) {
		t.Error("HasRecords must hold for this pull request only")
	}
}

func TestLocalPostRoundFromElsewhereWarns(t *testing.T) {
	g, p := newLocalPoster(t)
	g.review("app[bot]", "Bot", "<!-- pr-review:v1 round=3 head="+lpSHA2+" -->", lpSHA2)
	plan := lpPlan(t, p, lpSHA1)
	wantEq(t, "round", plan.Round, 4)
	wantEq(t, "warnings", len(plan.Warnings), 1)
}

func TestLocalPostIgnoresForgedMarker(t *testing.T) {
	g, p := newLocalPoster(t)
	g.review("stranger", "User", "<!-- pr-review:v1 round=9 head="+lpSHA1+" -->", lpSHA1)
	plan := lpPlan(t, p, lpSHA1)
	if plan.Posted != nil || plan.Round != 1 {
		t.Errorf("plan = %+v, want round 1, not posted", plan)
	}
}

func TestLocalPostNewBaseIsNewRound(t *testing.T) {
	g, p := newLocalPoster(t)
	res := lpResult(t, p, lpSHA1, 1, "one")
	if _, err := p.Post(context.Background(), lpPlan(t, p, lpSHA1), res, false); err != nil {
		t.Fatal(err)
	}
	g.base = "release"
	plan := lpPlan(t, p, lpSHA1)
	if plan.Posted != nil || plan.Round != 2 {
		t.Errorf("plan = %+v, want round 2, not posted", plan)
	}
}

func TestLocalPostFoldsRefusedInlineComments(t *testing.T) {
	g, p := newLocalPoster(t)
	g.refuseInline = true
	res := lpResult(t, p, lpSHA1, 1, "one")
	if _, err := p.Post(context.Background(), lpPlan(t, p, lpSHA1), res, false); err != nil {
		t.Fatal(err)
	}
	wantEq(t, "posts", len(g.posts), 2)
	body := g.posts[1]["body"].(string)
	wantEq(t, "inline", len(g.posts[1]["comments"].([]any)), 0)
	for _, want := range []string{"problem text", "logo.png"} {
		if !strings.Contains(body, want) {
			t.Errorf("folded body misses %q:\n%s", want, body)
		}
	}
}

func TestLocalPostRefusals(t *testing.T) {
	for name, change := range map[string]func(*lpGitHub, *ReplayResult){
		"closed":         func(g *lpGitHub, _ *ReplayResult) { g.state = "closed" },
		"head moved":     func(g *lpGitHub, _ *ReplayResult) { g.head = lpSHA2 },
		"forbidden tool": func(_ *lpGitHub, r *ReplayResult) { r.Forbidden = []string{"Bash"} },
	} {
		t.Run(name, func(t *testing.T) {
			g, p := newLocalPoster(t)
			res := lpResult(t, p, lpSHA1, 1, "one")
			plan := lpPlan(t, p, lpSHA1)
			change(g, &res)
			if _, err := p.Post(context.Background(), plan, res, false); err == nil {
				t.Error("posted, want an error")
			}
			wantEq(t, "posts", len(g.posts), 0)
		})
	}
}

func TestLocalPostFailureIsNotARound(t *testing.T) {
	g, p := newLocalPoster(t)
	g.failPost = true
	res := lpResult(t, p, lpSHA1, 1, "one")
	if _, err := p.Post(context.Background(), lpPlan(t, p, lpSHA1), res, false); err == nil {
		t.Fatal("want an error")
	}
	plan := lpPlan(t, p, lpSHA1)
	if plan.Posted != nil || plan.Round != 1 {
		t.Errorf("plan = %+v, want round 1, not posted", plan)
	}
}

func TestLocalPostSavedMustMatch(t *testing.T) {
	g, p := newLocalPoster(t)
	lpResult(t, p, lpSHA1, 1, "one")
	plan := lpPlan(t, p, lpSHA1)
	if saved, err := p.Saved(plan, true); err != nil || saved != nil {
		t.Errorf("observe: Saved = %v, %v; want nil", saved, err)
	}
	g.base = "release"
	if saved, err := p.Saved(lpPlan(t, p, lpSHA1), false); err != nil || saved != nil {
		t.Errorf("other base: Saved = %v, %v; want nil", saved, err)
	}
}

// A saved result is posted only for the setting it was made with, whatever
// source gives it.
func TestLocalPostSavedLanguage(t *testing.T) {
	const moved = "3333333333333333333333333333333333333333"
	auto := ReviewLanguage{Used: "Vietnamese", Setting: AutoLanguage, Source: LanguageUnset}
	fixed := ReviewLanguage{Used: "vi", Setting: "vi", Source: LanguageFromOverride}
	fromFile := ReviewLanguage{Used: "vi", Setting: "vi", Source: LanguageFromRepository, File: FileLanguage{Value: "vi"}}
	for _, c := range []struct {
		name   string
		made   ReviewLanguage
		now    LanguageChoice
		base   string // the base commit now; "" for the result's
		config string // the file there
		want   bool
	}{
		{name: "auto both times", made: auto, want: true},
		{name: "auto, then auto by override", made: auto, now: LanguageChoice{Override: language("AUTO")}, want: true},
		{name: "auto, then the language it gave", made: auto, now: LanguageChoice{Override: language("Vietnamese")}},
		{name: "auto, then a default", made: auto, now: LanguageChoice{Default: language("vi")}},
		{name: "fixed, then the same", made: fixed, now: LanguageChoice{Override: language("VI")}, want: true},
		{name: "fixed by override, then by default", made: fixed, now: LanguageChoice{Default: language("vi")}, want: true},
		{name: "fixed, then another", made: fixed, now: LanguageChoice{Override: language("en")}},
		{name: "fixed, then nothing", made: fixed},
		{name: "file both times", made: fromFile, want: true},
		{name: "file, then an override", made: fromFile, now: LanguageChoice{Override: language("auto")}},
		{name: "base moved, file added", made: auto, base: moved, config: "language: vi\n"},
		{name: "base moved, file the same", made: fromFile, base: moved, config: "language: vi\n", want: true},
		{name: "base moved, file dropped the key", made: fromFile, base: moved, config: "companions: []\n"},
		{name: "base moved, bad file, auto", made: auto, base: moved, config: "language: v1\n", want: true},
		{name: "saved before languages were recorded", made: ReviewLanguage{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			g, p := newLocalPoster(t)
			res := lpResult(t, p, lpSHA1, 1, "one")
			res.Language = c.made
			if err := writeReview(p.OutDir, res.Target.Key(1), &res); err != nil {
				t.Fatal(err)
			}
			if c.base != "" {
				g.baseSHA, g.config = c.base, map[string]string{c.base: c.config}
			}
			p.Lang = c.now
			saved, err := p.Saved(lpPlan(t, p, lpSHA1), false)
			if err != nil || (saved != nil) != c.want {
				t.Errorf("Saved = %v, %v; want a result: %v", saved != nil, err, c.want)
			}
		})
	}
}

// TestLocalPostSavedRepositoryFile is the Combination table's second reader:
// each answer GitHub can give for .github/pr-review.yml at a moved base
// commit, crossed with the override and the default, and what it makes of a
// saved result whose setting was auto. As in Prepare, what is not a regular
// file is no file. When the file cannot be read, whether the result matches is
// not known: an error, not a new paid Round.
//
// An invalid or empty value has no column: ParseLanguage refuses it before
// Saved can run (see TestLanguageCombinations).
func TestLocalPostSavedRepositoryFile(t *testing.T) {
	entry := func(name, typ string) string {
		return fmt.Sprintf(`{"name":%q,"path":".github/%s","type":%q,"sha":%q}`, name, name, typ, lpSHA1)
	}
	const posted, again, stops = "the saved result is posted", "the Round is run again", "the command stops"
	defaults := [3]string{"", "auto", "vi"}
	// With an override the file is not read and no default is looked at, so
	// neither can change the outcome: the override alone decides, for every
	// answer and every default.
	overrides := map[string]string{"auto": posted, "vi": again}
	for _, c := range []struct {
		name   string
		answer func(g *lpGitHub)
		want   [3]string    // without an override, for each of defaults
		file   FileLanguage // what the posted result records, when the file is read
	}{
		{name: "file with another language", answer: func(g *lpGitHub) { g.config[lpSHA1] = "language: vi\n" },
			want: [3]string{again, again, again}},
		{name: "file with the same setting", answer: func(g *lpGitHub) { g.config[lpSHA1] = "language: auto\n" },
			want: [3]string{posted, posted, posted}, file: FileLanguage{Value: "auto"}},
		{name: "file without a language", answer: func(g *lpGitHub) { g.config[lpSHA1] = "companions: []\n" },
			want: [3]string{posted, posted, again}},
		{name: "file with a bad language", answer: func(g *lpGitHub) { g.config[lpSHA1] = "language: v1\n" },
			want: [3]string{posted, posted, again}, file: FileLanguage{Value: "v1"}},
		{name: "file that is not YAML", answer: func(g *lpGitHub) { g.config[lpSHA1] = "language: [\n" },
			want: [3]string{posted, posted, again}, file: FileLanguage{Problem: companionConfigPath + " is not valid YAML"}},
		{name: "file over the size cap", answer: func(g *lpGitHub) { g.config[lpSHA1] = "language: vi\n" + strings.Repeat("#", maxCompanionConfigBytes) },
			want: [3]string{posted, posted, again}, file: FileLanguage{Problem: companionConfigPath + " is over 16 KB"}},
		{name: "listing without the file", answer: func(g *lpGitHub) { g.folder = "[" + entry("other.yml", "file") + "]" },
			want: [3]string{posted, posted, again}},
		{name: "file is a symbolic link", answer: func(g *lpGitHub) { g.folder = "[" + entry("pr-review.yml", "symlink") + "]" },
			want: [3]string{posted, posted, again}},
		{name: "file is a folder", answer: func(g *lpGitHub) { g.folder = "[" + entry("pr-review.yml", "dir") + "]" },
			want: [3]string{posted, posted, again}},
		{name: "no .github", answer: func(g *lpGitHub) { g.folderStatus = http.StatusNotFound },
			want: [3]string{posted, posted, again}},
		{name: ".github is a file", answer: func(g *lpGitHub) { g.folder = entry("", "file") },
			want: [3]string{posted, posted, again}},
		{name: ".github is a symbolic link", answer: func(g *lpGitHub) { g.folder = "\n " + entry("", "symlink") },
			want: [3]string{posted, posted, again}},
		{name: ".github is a submodule", answer: func(g *lpGitHub) { g.folder = entry("", "submodule") },
			want: [3]string{posted, posted, again}},
		{name: "listing is not JSON", answer: func(g *lpGitHub) { g.folder = "<html>" },
			want: [3]string{stops, stops, stops}},
		{name: "server error for the listing", answer: func(g *lpGitHub) { g.folderStatus = http.StatusBadGateway },
			want: [3]string{stops, stops, stops}},
		{name: "listed file is not base64", answer: func(g *lpGitHub) { g.blob = `{"content":"%%%"}` },
			want: [3]string{stops, stops, stops}},
		{name: "listed file is not JSON", answer: func(g *lpGitHub) { g.blob = "<html>" },
			want: [3]string{stops, stops, stops}},
		{name: "listed file is not found", answer: func(g *lpGitHub) { g.blobStatus = http.StatusNotFound },
			want: [3]string{stops, stops, stops}},
		{name: "server error for the file", answer: func(g *lpGitHub) { g.blobStatus = http.StatusBadGateway },
			want: [3]string{stops, stops, stops}},
	} {
		check := func(override, def, want string, file FileLanguage) {
			t.Run(fmt.Sprintf("%s/override %q/default %q", c.name, override, def), func(t *testing.T) {
				g, p := newLocalPoster(t)
				lpResult(t, p, lpSHA1, 1, "one")
				g.baseSHA, g.config = lpSHA1, map[string]string{}
				c.answer(g)
				if override != "" {
					p.Lang.Override = language(override)
				}
				if def != "" {
					p.Lang.Default = language(def)
				}
				saved, err := p.Saved(lpPlan(t, p, lpSHA1), false)
				got := again
				switch {
				case err != nil && saved == nil && strings.Contains(err.Error(), "read "+companionConfigPath):
					got = stops
				case err != nil:
					t.Fatalf("Saved = %v, %v", saved, err)
				case saved != nil:
					got = posted
					wantEq(t, "file", saved.Language.File, file)
				}
				if got != want {
					t.Errorf("%s (%v), want: %s", got, err, want)
				}
			})
		}
		for i, def := range defaults {
			check("", def, c.want[i], c.file)
			for override, want := range overrides {
				check(override, def, want, FileLanguage{})
			}
		}
	}
}

// TestLocalPostSavedStateAndUnreadableFile crosses what the saved result
// records with whether .github/pr-review.yml is read at all, GitHub answering
// 502 for it: read only at a moved base commit, without an override, for a
// result that records its setting.
//
// The other crossings cannot differ. Any answer that is no error gives a
// setting, which is compared with the recorded one whatever the state (see
// TestLocalPostSavedLanguage and TestLocalPostSavedRepositoryFile). An error
// stops the command before the default is looked at. A result that records no
// setting matches none, since a resolved setting is never empty.
func TestLocalPostSavedStateAndUnreadableFile(t *testing.T) {
	const posted, again, stops = "the saved result is posted", "the Round is run again", "the command stops"
	for _, c := range []struct {
		name                         string
		made                         ReviewLanguage
		moved, movedOverride, sameAt string // base moved; base moved, override vi; base not moved
	}{
		{"no setting recorded", ReviewLanguage{}, again, again, again},
		{"auto", ReviewLanguage{Used: "English", Setting: AutoLanguage, Source: LanguageUnset}, stops, again, posted},
		{"from the repository's file", ReviewLanguage{Used: "vi", Setting: "vi", Source: LanguageFromRepository, File: FileLanguage{Value: "vi"}},
			stops, posted, posted},
		{"fixed by the override", ReviewLanguage{Used: "vi", Setting: "vi", Source: LanguageFromOverride}, stops, posted, again},
	} {
		check := func(when, base, override, want string) {
			t.Run(c.name+"/"+when, func(t *testing.T) {
				g, p := newLocalPoster(t)
				res := lpResult(t, p, lpSHA1, 1, "one") // made at the base commit lpSHA2
				res.Language = c.made
				if err := writeReview(p.OutDir, res.Target.Key(1), &res); err != nil {
					t.Fatal(err)
				}
				g.baseSHA, g.folderStatus = base, http.StatusBadGateway
				if override != "" {
					p.Lang.Override = language(override)
				}
				saved, err := p.Saved(lpPlan(t, p, lpSHA1), false)
				got := again
				switch {
				case err != nil && saved == nil && strings.Contains(err.Error(), "read "+companionConfigPath):
					got = stops
				case err != nil:
					t.Fatalf("Saved = %v, %v", saved, err)
				case saved != nil:
					got = posted
				}
				if got != want {
					t.Errorf("%s (%v), want: %s", got, err, want)
				}
			})
		}
		check("base moved", lpSHA1, "", c.moved)
		check("base moved, override", lpSHA1, "vi", c.movedOverride)
		check("base not moved", lpSHA2, "", c.sameAt)
	}
}

// A Round posted in another language is recognised by its hidden markers.
func TestLocalPostEarlierRoundInAnotherLanguage(t *testing.T) {
	g, p := newLocalPoster(t)
	f := Finding{ID: "nil-user", Severity: "P1", Title: "Người dùng rỗng làm hỏng trang", Path: "a.go", Line: 3,
		Problem: "Không kiểm tra giá trị rỗng", Breaks: "Trang báo lỗi", Fix: "Thêm kiểm tra", Reach: "GET /"}
	res := ReplayResult{Target: lpTarget(lpSHA1), BaseRef: "main", Open: []Finding{f}, Score: 3}
	res.Review = Render(RenderInput{Target: res.Target, Round: 1, Data: Data{Summary: "Thêm trang mới."}, Open: res.Open,
		Anchors: Anchors{"a.go": {3: true}}})
	if _, err := p.Post(context.Background(), lpPlan(t, p, lpSHA1), res, false); err != nil {
		t.Fatal(err)
	}
	inline := res.Review.Comments[0].Body
	for _, s := range []string{res.Review.Body, inline} {
		if !strings.Contains(s, "Người dùng rỗng") {
			t.Fatalf("the earlier Review is not in Vietnamese:\n%s", s)
		}
	}
	if again := lpPlan(t, p, lpSHA1); again.Posted == nil {
		t.Error("the same commit is not seen as reviewed")
	}
	g.comments = []map[string]any{
		{"id": 10, "pull_request_review_id": 1, "user": map[string]any{"login": "me"}, "body": inline},
		{"id": 11, "in_reply_to_id": 10, "user": map[string]any{"login": "dev"}, "body": "đã sửa"},
	}
	g.head = lpSHA2
	p.Lang = LanguageChoice{Override: language("en")}
	plan := lpPlan(t, p, lpSHA2)
	wantEq(t, "round", plan.Round, 2)
	wantEq(t, "warnings", len(plan.Warnings), 0)
	if len(plan.Prior) != 1 || plan.Prior[0].Title != f.Title || len(plan.Prior[0].Replies) != 1 ||
		plan.Prior[0].Replies[0].Body != "đã sửa" {
		t.Errorf("Prior = %+v", plan.Prior)
	}
}

// GitHub names have no letter case: a result saved as O/R is that of o/r, and
// no other repository's.
func TestLocalPostSavedIgnoresRepositoryCase(t *testing.T) {
	for name, c := range map[string]struct {
		made func(*Target)
		want bool
	}{
		"owner and repository in other letters": {func(x *Target) { x.Owner, x.Repo = "O", "R" }, true},
		"another owner":                         {func(x *Target) { x.Owner = "p" }, false},
		"another repository":                    {func(x *Target) { x.Repo = "s" }, false},
		"another number":                        {func(x *Target) { x.Number = 8 }, false},
		"another commit":                        {func(x *Target) { x.SHA = lpSHA2 }, false},
	} {
		t.Run(name, func(t *testing.T) {
			_, p := newLocalPoster(t)
			res := lpResult(t, p, lpSHA1, 1, "one")
			c.made(&res.Target)
			// Under o/r's name, so that only the content tells them apart.
			if err := writeReview(p.OutDir, lpTarget(lpSHA1).Key(1), &res); err != nil {
				t.Fatal(err)
			}
			if saved, err := p.Saved(lpPlan(t, p, lpSHA1), false); err != nil || (saved != nil) != c.want {
				t.Errorf("Saved = %v, %v; want a result: %v", saved != nil, err, c.want)
			}
		})
	}
}

// The Review that GitHub refuses with inline comments is rendered again with the
// same decisions.
func TestLocalPostFoldsWithAcceptances(t *testing.T) {
	g, p := newLocalPoster(t)
	g.refuseInline = true
	res := lpResult(t, p, lpSHA1, 1, "one")
	res.LeaveAsIs = true
	res.Accepted = []AcceptedFinding{{Finding: Finding{ID: "two", Severity: "P1", Title: "Two", Path: "a.go", Line: 4}, Acceptance: Acceptance{Login: "octocat", Reason: "ok"}}}
	if _, err := p.Post(context.Background(), lpPlan(t, p, lpSHA1), res, false); err != nil {
		t.Fatal(err)
	}
	body := g.posts[1]["body"].(string)
	for _, want := range []string{leaveAsIsNote, "## Accepted\n\n- **P1** Two (`a.go:4`), left as is by `octocat`: ok"} {
		if !strings.Contains(body, want) {
			t.Errorf("folded body misses %q:\n%s", want, body)
		}
	}
}

// A caller that does not ask for acceptances gets every previous Finding as
// open, also one accepted meanwhile, and causes no request it did not before.
func TestLocalPostPlanWithoutLeaveAsIs(t *testing.T) {
	g, p := newLocalPoster(t)
	res := lpResult(t, p, lpSHA1, 1, "one")
	res.Accepted = []AcceptedFinding{{Finding: Finding{ID: "two", Severity: "P1", Title: "Two", Path: "a.go", Line: 4, FirstRound: 1}, Acceptance: Acceptance{Login: "octocat", CommentID: 11}}}
	if _, err := p.Post(context.Background(), lpPlan(t, p, lpSHA1), res, false); err != nil {
		t.Fatal(err)
	}
	g.comments = []map[string]any{
		{"id": 10, "pull_request_review_id": 1, "user": map[string]any{"login": "me", "type": "User"}, "body": "x <!-- pr-review:finding id=one -->"},
		{"id": 11, "in_reply_to_id": 10, "user": map[string]any{"login": "octocat", "type": "User"}, "body": "Left as is: ok"},
	}
	g.head = lpSHA2
	plan := lpPlan(t, p, lpSHA2)
	wantEq(t, "prior", priorIDs(plan.Prior), []string{"one", "two"})
	wantEq(t, "replies", len(plan.Prior[0].Replies), 1)
	wantEq(t, "decisions", len(plan.Accepted)+len(plan.Refused)+len(plan.Unanswered), 0)
}
