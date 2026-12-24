package claude_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/oNguyenNgocTrung/pr-review/claude"
)

// An answer counts although something Claude Code started outlives it and
// still holds its output.
func TestChecksReadAnAnswerWhoseOutputStaysOpen(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "claude")
	body := `#!/bin/sh
sleep 5 &
case "$1" in
--help) echo "--restricted --json-schema" ;;
*) echo '{"loggedIn": true}' ;;
esac
`
	if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	r := claude.Runner{Bin: bin}
	if missing, err := r.MissingFlags(context.Background()); err != nil || len(missing) != 1 || missing[0] != "--tools" {
		t.Errorf("missing flags %q, %v; want --tools", missing, err)
	}
	if in, err := r.LoggedIn(context.Background()); err != nil || !in {
		t.Errorf("logged in %t, %v; want true", in, err)
	}
}
