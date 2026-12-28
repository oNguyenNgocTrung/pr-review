package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/oNguyenNgocTrung/pr-review/review"
)

// A file whose name git writes in quotes in a diff is listed by its name when it
// was not read, and a Finding on a line it adds has an inline comment.
func TestAccentedFileName(t *testing.T) {
	const name = "trang-é.rb"
	f := discussed(t)
	f.pushChange(t, func(src string) {
		if err := os.WriteFile(filepath.Join(src, name), []byte("puts 'trang 1'\nputs 'trang 2'\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	f.answers(t, map[string]any{"language": "English", "summary": "Prints pages.", "diagram": "", "pre_existing": []any{},
		"candidates": []review.Candidate{{ID: "wrong-page", Severity: "P1", Kind: "bug", Title: "Wrong page", Path: name, Line: 2, Claim: "claim"}}},
		review.Verdict{Verdict: "confirmed", Severity: "P1", Reason: "r", Problem: "p", Breaks: "b", Fix: "f", Reach: "r",
			Evidence: []review.Evidence{{Path: name, Line: 2, Quote: "puts 'trang 2'"}}})
	_, posted, _ := f.round(t, "-post")
	wants(t, "the Review", posted, "(1 of 1 parts, 2 files): `app/a.rb`, `"+name+"`\n", "Wrong page (`"+name+":2`)")
	if len(f.comments) != 1 || f.comments[0].at != name+":2" {
		t.Errorf("inline comments = %+v, want one at %s:2", f.comments, name)
	}
}
