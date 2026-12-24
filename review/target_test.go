package review

import (
	"errors"
	"regexp"
	"strings"
	"testing"
)

func TestParseArgs(t *testing.T) {
	sha := strings.Repeat("a", 40)
	got, err := ParseArgs("AcmeCorp/big_app#242@" + sha)
	if err != nil || got != (Target{"AcmeCorp", "big_app", 242, sha}) {
		t.Fatalf("got %+v, %v", got, err)
	}
	if got.String() != "AcmeCorp/big_app#242@"+sha || got.Short() != "AcmeCorp-big_app-242-aaaaaaa" {
		t.Fatal(got.String(), got.Short())
	}
	for _, bad := range []string{"", "big_app#1@" + sha, "o/r#0@" + sha, "o/r#1@abc",
		"o/r#1@" + strings.ToUpper(sha), "o/..#1@" + sha, "o/.#1@" + sha,
		"o/r#1@" + sha + " --model x", "o/r #1@" + sha, "o/r#1@" + sha + "\n", "o/r/x#1@" + sha} {
		if _, err := ParseArgs(bad); !errors.Is(err, ErrBadArgs) {
			t.Errorf("%q: want ErrBadArgs, got %v", bad, err)
		}
	}
}

func TestAllow(t *testing.T) {
	a := Allow{"AcmeCorp/big_app"}
	if err := a.Check(Target{Owner: "acmecorp", Repo: "BIG_APP"}); err != nil {
		t.Fatal(err) // GitHub names ignore letter case
	}
	if err := a.Check(Target{Owner: "someone", Repo: "big_app"}); !errors.Is(err, ErrRepoNotAllowed) {
		t.Fatal(err)
	}
}

func TestAllowWholeOwner(t *testing.T) {
	a := Allow{"AcmeOrg/*", "me/one"}
	for _, tc := range []struct {
		owner, repo string
		ok          bool
	}{
		{"acmeorg", "anything", true},
		{"AcmeOrg", "new-repo", true},
		{"me", "one", true},
		{"me", "two", false},
		{"AcmeOrgX", "r", false},
		{"Acme", "Org/x", false},
	} {
		if err := a.Check(Target{Owner: tc.owner, Repo: tc.repo}); (err == nil) != tc.ok {
			t.Errorf("%s/%s: err = %v, want allowed %v", tc.owner, tc.repo, err, tc.ok)
		}
	}
	// Only "<owner>/*" is a pattern.
	for _, entry := range []string{"*/*", "*", "/*", "me/o*", "*/one"} {
		if err := (Allow{entry}).Check(Target{Owner: "me", Repo: "one"}); err == nil {
			t.Errorf("entry %q allows me/one", entry)
		}
	}
}

func TestTargetKey(t *testing.T) {
	sha := "0123456789abcdef0123456789abcdef01234567"
	tg := Target{Owner: "AcmeCorp", Repo: "Big_App", Number: 242, SHA: sha}
	if got, want := tg.Key(3), "acmecorp__big_app-242-0123456789ab-r3"; got != want {
		t.Errorf("Key = %q, want %q", got, want)
	}
	other := func(mod func(*Target)) Target {
		x := Target{Owner: "a", Repo: "b", Number: 1, SHA: sha}
		mod(&x)
		return x
	}
	pairs := [][2]string{
		// The owner never holds "_", so "__" cannot shift between owner and repo.
		{Target{Owner: "a-b", Repo: "c", Number: 1, SHA: sha}.Key(1), Target{Owner: "a", Repo: "b-c", Number: 1, SHA: sha}.Key(1)},
		{other(func(x *Target) { x.SHA = "0123456aaaaa" + sha[12:] }).Key(1), other(func(x *Target) { x.SHA = "0123456bbbbb" + sha[12:] }).Key(1)},
		{other(func(*Target) {}).Key(1), other(func(*Target) {}).Key(2)},
		{Target{Owner: "a", Repo: "b_c", Number: 1, SHA: sha}.Key(1), Target{Owner: "a_b", Repo: "c", Number: 1, SHA: sha}.Key(1)},
	}
	for _, p := range pairs {
		if p[0] == p[1] {
			t.Errorf("two targets share the key %q", p[0])
		}
	}
	keyRe := regexp.MustCompile(`^[a-z0-9._-]+$`)
	for _, k := range []string{tg.Key(1), pairs[0][0], pairs[0][1], pairs[3][0]} {
		if !keyRe.MatchString(k) {
			t.Errorf("key %q holds a character outside [a-z0-9._-]", k)
		}
	}
	// The assumption behind "__": a valid Target's owner never holds "_".
	if _, err := ParseArgs("a_b/c#1@" + sha); !errors.Is(err, ErrBadArgs) {
		t.Errorf("an owner with \"_\" parsed: %v", err)
	}
	if !workspaceNameRe.MatchString(tg.Key(1) + "-1764633600000000000") {
		t.Errorf("a Workspace name of %q does not match workspaceNameRe", tg.Key(1))
	}
}
