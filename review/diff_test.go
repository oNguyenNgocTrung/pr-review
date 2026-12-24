package review

import "testing"

// fixtureDiff has the shape of `git diff -M` output: a file with two hunks, a
// new file, a deleted file, a renamed+edited file, a binary file and a
// "\ No newline at end of file" marker.
const fixtureDiff = `diff --git a/app/a.rb b/app/a.rb
index 58b8997..2bdef41 100644
--- a/app/a.rb
+++ b/app/a.rb
@@ -1,3 +1,3 @@
 l1
-l2
+l2 changed
 l3
@@ -10,3 +10,4 @@ def run
 l10
+l10b
 l11
 l12
diff --git a/app/deleted.rb b/app/deleted.rb
deleted file mode 100644
index 71ac1b5..0000000
--- a/app/deleted.rb
+++ /dev/null
@@ -1,2 +0,0 @@
-a
-b
diff --git a/app/new.rb b/app/new.rb
new file mode 100644
index 0000000..2fe4df4
--- /dev/null
+++ b/app/new.rb
@@ -0,0 +1,2 @@
+n1
+n2
diff --git a/app/renamed_old.rb b/app/renamed_new.rb
similarity index 82%
rename from app/renamed_old.rb
rename to app/renamed_new.rb
index 9f6bf66..b7c0922 100644
--- a/app/renamed_old.rb
+++ b/app/renamed_new.rb
@@ -1,4 +1,4 @@
 x
 y
-z
+z2
 w
diff --git a/notes.txt b/notes.txt
index 117827f..07aad1e 100644
--- a/notes.txt
+++ b/notes.txt
@@ -1 +1 @@
-old
\ No newline at end of file
+new
\ No newline at end of file
diff --git a/x.png b/x.png
index 5f8451d..9d9b48a 100644
Binary files a/x.png and b/x.png differ
`

func TestParseDiff(t *testing.T) {
	a := ParseDiff([]byte(fixtureDiff))
	// hunk "@@ -10,3 +10,4 @@" of app/a.rb: 10 context, 11 added, 12 context, 13 context
	for _, l := range []int{1, 2, 3, 10, 11, 12, 13} {
		if !a.Has("app/a.rb", l) {
			t.Errorf("app/a.rb:%d must hold a comment", l)
		}
	}
	for _, l := range []int{0, 4, 9, 14} {
		if a.Has("app/a.rb", l) {
			t.Errorf("app/a.rb:%d is outside every hunk and must not hold a comment", l)
		}
	}
	if !a.Has("app/new.rb", 1) || !a.Has("app/new.rb", 2) || a.Has("app/new.rb", 3) {
		t.Error("new file")
	}
	if len(a["app/deleted.rb"]) != 0 {
		t.Error("a deleted file has no line on the new side")
	}
	if !a.Has("app/renamed_new.rb", 3) || a.Has("app/renamed_old.rb", 3) {
		t.Error("a rename goes by its new path")
	}
	if !a.Has("notes.txt", 1) || a.Has("notes.txt", 2) {
		t.Error("the `\\ No newline` line must not count")
	}
	if len(a["x.png"]) != 0 {
		t.Error("binary file")
	}
	if a.Has("nope.rb", 1) || a.Has("app/a.rb", 0) {
		t.Error("the default is false")
	}
}

func TestParseDiffContentLooksLikeHeader(t *testing.T) {
	// Removed line "-- x" shows as "--- x"; added line "++ y" shows as "+++ y".
	d := "diff --git a/f.txt b/f.txt\n--- a/f.txt\n+++ b/f.txt\n@@ -1,2 +1,2 @@\n--- x\n+++ y\n ctx\n"
	a := ParseDiff([]byte(d))
	if !a.Has("f.txt", 1) || !a.Has("f.txt", 2) || a.Has("f.txt", 3) || len(a) != 1 {
		t.Fatalf("got %v", a)
	}
}

func TestParseDiffQuotedPath(t *testing.T) {
	d := "--- a/\"d\\303\\251p.rb\"\n+++ \"b/d\\303\\251p.rb\"\n@@ -0,0 +1 @@\n+x\n"
	if !ParseDiff([]byte(d)).Has("dép.rb", 1) {
		t.Fatal("quoted path")
	}
}

func TestParseDiffGarbage(t *testing.T) {
	if got := ParseDiff([]byte("not a diff\n@@ broken\n+++ \n")); len(got) != 0 {
		t.Fatal(got)
	}
	_ = ParseDiff(nil)
}
