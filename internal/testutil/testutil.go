// Package testutil gives tests the fakeclaude binary, which stands in for the
// Claude CLI: no test calls Claude.
package testutil

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

var (
	buildOnce sync.Once
	fakeBin   string
	buildErr  error
)

// FakeClaude builds the fakeclaude command once per test binary and returns its path.
func FakeClaude(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		_, file, _, _ := runtime.Caller(0)
		dir, err := os.MkdirTemp("", "fakeclaude")
		if err != nil {
			buildErr = err
			return
		}
		fakeBin = filepath.Join(dir, "claude")
		out, err := exec.Command("go", "build", "-o", fakeBin, filepath.Join(filepath.Dir(file), "fakeclaude")).CombinedOutput()
		if err != nil {
			buildErr = fmt.Errorf("%v: %s", err, out)
		}
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	return fakeBin
}

// FakeClaudeRecording copies the fake into a fresh directory and makes it
// record what it saw (argv, working directory, environment). It returns the
// binary and the record path: <record>.calls holds one file per run.
func FakeClaudeRecording(t *testing.T) (bin, record string) {
	t.Helper()
	b, err := os.ReadFile(FakeClaude(t))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bin = filepath.Join(dir, "claude")
	if err := os.WriteFile(bin, b, 0o755); err != nil {
		t.Fatal(err)
	}
	record = filepath.Join(t.TempDir(), "rec")
	if err := os.WriteFile(filepath.Join(dir, "record-to"), []byte(record), 0o644); err != nil {
		t.Fatal(err)
	}
	return bin, record
}

// Call is one run of the fake, as it recorded it.
type Call struct {
	Args []string `json:"args"`
	Cwd  string   `json:"cwd"`
	Env  []string `json:"env"`
}

// ReadCalls returns every run recorded under record (see
// FakeClaudeRecording), in the order they started.
func ReadCalls(t *testing.T, record string) []Call {
	t.Helper()
	entries, err := os.ReadDir(record + ".calls")
	if err != nil {
		t.Fatalf("the fake recorded no calls: %v", err)
	}
	type stamped struct {
		at int64
		c  Call
	}
	var all []stamped
	for _, e := range entries {
		_, rest, _ := strings.Cut(strings.TrimSuffix(e.Name(), ".json"), "-")
		at, _ := strconv.ParseInt(rest, 10, 64)
		b, err := os.ReadFile(filepath.Join(record+".calls", e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var c Call
		if err := json.Unmarshal(b, &c); err != nil {
			t.Fatal(err)
		}
		all = append(all, stamped{at, c})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].at < all[j].at })
	out := make([]Call, len(all))
	for i, s := range all {
		out[i] = s.c
	}
	return out
}
