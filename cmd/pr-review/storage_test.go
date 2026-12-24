package main

import (
	"bytes"
	"encoding/base64"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oNguyenNgocTrung/pr-review/internal/testutil"
)

// filesHolding lists the files under dir that hold one of words.
func filesHolding(t *testing.T, dir string, words ...string) (found []string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(p)
		for _, w := range words {
			if bytes.Contains(b, []byte(w)) {
				found = append(found, p)
			}
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func exists(t *testing.T, pattern string) {
	t.Helper()
	if got, err := filepath.Glob(pattern); err != nil || len(got) != 1 {
		t.Errorf("%s matches %q, %v; want one", pattern, got, err)
	}
}

func isEmpty(t *testing.T, dir string) {
	t.Helper()
	if got, err := os.ReadDir(dir); err != nil || len(got) != 0 {
		t.Errorf("%s holds %v, %v; want nothing", dir, got, err)
	}
}

// A Round keeps everything under ~/.pr-review, prints where its Review is, and
// leaves the token, here of the gh login, in none of it.
func TestRunKeepsEverythingInTheHomeFolder(t *testing.T) {
	const token = "gho_from_login"
	record := reviewable(t).record
	t.Setenv("GH_TOKEN", "")
	ghFirst(t, "echo "+token)
	code, out := command("run", "https://github.com/acme/app/pull/7", "-keep")
	if code != 0 {
		t.Fatalf("code %d:\n%s", code, out)
	}
	root := filepath.Join(os.Getenv("HOME"), ".pr-review")
	exists(t, filepath.Join(root, "mirrors", "acme", "app.git"))
	exists(t, filepath.Join(root, "work", "acme__app-7-*"))
	md := filepath.Join(root, "out", "acme__app-7-*-r1.md")
	exists(t, md)
	if got, _ := filepath.Glob(md); len(got) == 1 && !strings.Contains(out, "\nmarkdown  "+got[0]+"\n") {
		t.Errorf("the path of the Review %s is not printed:\n%s", got[0], out)
	}
	isEmpty(t, ".")

	basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	if found := filesHolding(t, root, token, basic); len(found) > 0 {
		t.Errorf("the token is in %q", found)
	}
	for _, c := range testutil.ReadCalls(t, record) {
		if s := strings.Join(append(c.Args, c.Env...), "\n"); strings.Contains(s, token) || strings.Contains(s, basic) {
			t.Error("the token reached the claude process")
		}
	}
}

// Mirrors, Transcripts and results hold private source: only the user may
// enter ~/.pr-review. A folder that is already there keeps its mode.
func TestHomeFolderMode(t *testing.T) {
	root := func() string { return filepath.Join(os.Getenv("HOME"), ".pr-review") }
	mode := func() os.FileMode {
		t.Helper()
		fi, err := os.Stat(root())
		if err != nil {
			t.Fatal(err)
		}
		return fi.Mode().Perm()
	}
	reviewable(t)
	t.Setenv("GH_TOKEN", "tok")
	if code, out := command("run", pr7URL); code != 0 {
		t.Fatalf("code %d:\n%s", code, out)
	}
	if got := mode(); got != 0o700 {
		t.Errorf("a new folder has mode %o, want 700", got)
	}

	t.Setenv("HOME", t.TempDir())
	if err := os.Mkdir(root(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root(), 0o750); err != nil {
		t.Fatal(err)
	}
	if code, out := command("run", pr7URL); code != 0 {
		t.Fatalf("code %d:\n%s", code, out)
	}
	if got := mode(); got != 0o750 {
		t.Errorf("a folder of mode 750 now has %o", got)
	}
}

// Each flag moves its own part and leaves the others in the home folder.
func TestRunFlagsMoveEachPart(t *testing.T) {
	parts := map[string]string{"-out": "out", "-work": "work", "-mirror": "mirrors"}
	for flag := range parts {
		t.Run(flag, func(t *testing.T) {
			reviewable(t)
			t.Setenv("GH_TOKEN", "tok")
			dir := t.TempDir()
			if code, out := command("run", "https://github.com/acme/app/pull/7", "-keep", flag, dir); code != 0 {
				t.Fatalf("code %d:\n%s", code, out)
			}
			for f, name := range parts {
				at := filepath.Join(os.Getenv("HOME"), ".pr-review", name)
				if f == flag {
					if _, err := os.Stat(at); err == nil {
						t.Errorf("%s was made too", at)
					}
					at = dir
				}
				if got, err := os.ReadDir(at); err != nil || len(got) == 0 {
					t.Errorf("nothing in %s: %v", at, err)
				}
			}
		})
	}
}

func TestMaintainDefaultsToTheHomeFolder(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if code, out := command("maintain"); code != 0 || out != "" {
		t.Errorf("before any Round: code %d, %q; want 0 and nothing", code, out)
	}
	root := filepath.Join(os.Getenv("HOME"), ".pr-review")
	work := filepath.Join(root, "work", "o__r-7-aaaaaaaaaaaa-r1-1764633600000000000")
	temp := filepath.Join(root, "out", ".o__r-7-aaaaaaaaaaaa-r1.md.42.tmp")
	for _, dir := range []string{work, filepath.Dir(temp)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(temp, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-7 * time.Hour)
	for _, p := range []string{work, temp} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("git", "init", "-q", "--bare", filepath.Join(root, "mirrors", "o", "r.git")).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	code, out := command("maintain")
	for _, want := range []string{"removed   " + work + "\n", "removed   " + temp + "\n", "repacked  o/r\n"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("code %d, output lacks %q:\n%s", code, want, out)
		}
	}
}

// Without a home directory a part no flag places is an error; with every part
// placed none is needed.
func TestNoHomeDirectory(t *testing.T) {
	clearEnv(t)
	noGitHub(t)
	t.Setenv("HOME", "")
	t.Setenv("GH_TOKEN", "tok")
	for _, args := range [][]string{
		{"run", prURL},
		{"run", prURL, "-out", t.TempDir()},
		{"maintain"},
	} {
		code, out := command(args...)
		if code != 1 || !strings.Contains(out, "error: no home directory") || !strings.Contains(out, "-out, -work and -mirror") {
			t.Errorf("%q: code %d, want 1 and what to set:\n%s", args, code, out)
		}
	}
	if code, out := command("maintain", "-out", t.TempDir(), "-work", t.TempDir(), "-mirror", t.TempDir()); code != 0 {
		t.Errorf("maintain with every part placed: code %d:\n%s", code, out)
	}
}
