package main

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// buildCommand builds the command from this clone with more flags of go build
// and returns its path.
func buildCommand(t *testing.T, flags ...string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "pr-review")
	args := append(append([]string{"build", "-o", bin}, flags...), ".")
	if out, err := exec.Command("go", args...).CombinedOutput(); err != nil {
		t.Fatalf("go build: %v: %s", err, out)
	}
	return bin
}

// A released binary prints its tag. One built in a clone prints dev, although
// Go stamps the clone's commit into it.
func TestVersion(t *testing.T) {
	for _, c := range []struct {
		flags []string
		want  string
	}{
		{[]string{"-ldflags", "-X main.version=v1.2.3"}, "v1.2.3\n"},
		{nil, "dev\n"},
		{[]string{"-buildvcs=false"}, "dev\n"},
	} {
		if out, err := exec.Command(buildCommand(t, c.flags...), "version").CombinedOutput(); err != nil || string(out) != c.want {
			t.Errorf("%q: printed %q, %v; want %q", c.flags, out, err, c.want)
		}
	}
	if code, out := command("version", "now"); code != 1 || !strings.Contains(out, "version takes no arguments") || !strings.Contains(out, "usage:") {
		t.Errorf("version now: code %d, want 1 and the usage:\n%s", code, out)
	}
}
