package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// installedTool makes a home folder with a pr-review that the command takes
// for the running one, and returns it with the storage folder.
func installedTool(t *testing.T) (bin, root string) {
	t.Helper()
	clearEnv(t)
	noGitHub(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	bin, root = filepath.Join(home, "bin", "pr-review"), filepath.Join(home, ".pr-review")
	put(t, bin)
	old := executable
	executable = func() (string, error) { return bin, nil }
	t.Cleanup(func() { executable = old })
	answer(t, false, "")
	return bin, root
}

func put(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// answer makes text the standard input, of a terminal or not.
func answer(t *testing.T, terminal bool, text string) {
	t.Helper()
	oldIn, oldTerminal := stdin, stdinIsTerminal
	stdin, stdinIsTerminal = strings.NewReader(text), func() bool { return terminal }
	t.Cleanup(func() { stdin, stdinIsTerminal = oldIn, oldTerminal })
}

func there(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func TestUninstallKeepsTheData(t *testing.T) {
	bin, root := installedTool(t)
	put(t, filepath.Join(root, "out", "r.md"))
	code, out := command("uninstall")
	if code != 0 || there(bin) || !there(filepath.Join(root, "out", "r.md")) {
		t.Errorf("code %d, binary there %v, data there %v; want 0, the binary gone, the data kept", code, there(bin), there(root))
	}
	for _, want := range []string{"removed   " + bin + "\n", "kept      " + root, "rm -rf " + root + "\n", "PATH", "-out, -work or -mirror"} {
		if !strings.Contains(out, want) {
			t.Errorf("lacks %q:\n%s", want, out)
		}
	}
}

func TestUninstallWithoutData(t *testing.T) {
	for _, args := range [][]string{{"uninstall"}, {"uninstall", "-data", "-yes"}} {
		bin, root := installedTool(t)
		code, out := command(args...)
		if code != 0 || there(bin) || strings.Contains(out, "rm -rf") || !strings.Contains(out, "no folder "+root) {
			t.Errorf("%q: code %d, binary there %v:\n%s", args, code, there(bin), out)
		}
	}
	// With nothing to lose there is nothing to ask.
	bin, _ := installedTool(t)
	answer(t, true, "")
	if code, out := command("uninstall", "-data"); code != 0 || there(bin) || strings.Contains(out, "y/N") {
		t.Errorf("on a terminal: code %d, binary there %v:\n%s", code, there(bin), out)
	}
}

func TestUninstallDataAsks(t *testing.T) {
	for text, yes := range map[string]bool{"y\n": true, "Yes\n": true, " y \n": true, "y": true,
		"\n": false, "": false, "n\n": false, "yep\n": false, "no\ny\n": false} {
		bin, root := installedTool(t)
		file := filepath.Join(root, "out", "acme__app-7.posted.json")
		put(t, file)
		answer(t, true, text)
		code, out := command("uninstall", "-data")
		if there(bin) == yes || there(file) == yes || there(root) == yes || (code == 0) != yes {
			t.Errorf("%q: code %d, binary there %v, data there %v, want removed %v:\n%s", text, code, there(bin), there(file), yes, out)
		}
		question, after, asked := strings.Cut(out, "[y/N]")
		if !asked {
			t.Fatalf("%q: no question:\n%s", text, out)
		}
		for _, want := range []string{root, "Reviews", "Transcripts", "*.posted.json", "Mirrors", "running now", "-out, -work or -mirror"} {
			if !strings.Contains(question, want) {
				t.Errorf("before the question it lacks %q:\n%s", want, out)
			}
		}
		if strings.Contains(question, "removed ") || !yes && !strings.Contains(after, "Nothing was removed") {
			t.Errorf("%q:\n%s", text, out)
		}
	}
}

func TestUninstallDataWithoutATerminal(t *testing.T) {
	bin, root := installedTool(t)
	put(t, filepath.Join(root, "out", "r.md"))
	answer(t, false, "y\n")
	code, out := command("uninstall", "-data")
	if code != 1 || !there(bin) || !there(filepath.Join(root, "out", "r.md")) || !strings.Contains(out, "-yes") {
		t.Errorf("code %d, binary there %v, data there %v; want 1, all kept and -yes named:\n%s", code, there(bin), there(root), out)
	}
	if rest, _ := io.ReadAll(stdin); string(rest) != "y\n" {
		t.Error("it read the answer")
	}

	code, out = command("uninstall", "-data", "-yes")
	if code != 0 || there(bin) || there(root) || strings.Contains(out, "[y/N]") || !strings.Contains(out, "removed   "+root+"\n") {
		t.Errorf("-yes: code %d, binary there %v, data there %v:\n%s", code, there(bin), there(root), out)
	}
}

// The real file goes; a link to it is named, not touched.
func TestUninstallBehindALink(t *testing.T) {
	bin, root := installedTool(t)
	link := filepath.Join(filepath.Dir(root), "links", "pr-review")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bin, link); err != nil {
		t.Fatal(err)
	}
	executable = func() (string, error) { return link, nil }
	if code, out := command("uninstall"); code != 0 || there(bin) || !there(link) || !strings.Contains(out, link) {
		t.Errorf("code %d, binary there %v, link there %v:\n%s", code, there(bin), there(link), out)
	}
}

// A storage folder that is a link may lead to a folder that holds more: only
// what the tool keeps goes, and the folder itself when nothing else is in it.
func TestUninstallDataBehindALink(t *testing.T) {
	for _, foreign := range []bool{true, false} {
		bin, root := installedTool(t)
		real := filepath.Join(filepath.Dir(root), "disk", "shared")
		for _, part := range []string{"out", "work", "mirrors"} {
			put(t, filepath.Join(real, part, "x"))
		}
		theirs := filepath.Join(real, "photos", "cat.jpg")
		if foreign {
			put(t, theirs)
		}
		if err := os.Symlink(real, root); err != nil {
			t.Fatal(err)
		}
		// The command uninstall prints must keep to the same.
		put(t, bin)
		_, out := command("uninstall")
		if strings.Contains(out, "rm -rf "+root) || strings.Contains(out, real+"\n") || !strings.Contains(out, filepath.Join(real, "mirrors")) {
			t.Errorf("the command it prints removes more than the tool's folders:\n%s", out)
		}

		put(t, bin)
		code, out := command("uninstall", "-data", "-yes")
		if code != 0 || there(bin) || there(root) || !there(filepath.Dir(real)) {
			t.Errorf("code %d, binary there %v, link there %v:\n%s", code, there(bin), there(root), out)
		}
		for _, part := range []string{"out", "work", "mirrors"} {
			if there(filepath.Join(real, part)) {
				t.Errorf("%s is still there", part)
			}
		}
		if there(theirs) != foreign || there(real) != foreign {
			t.Errorf("foreign file %v: it is there %v, its folder %v", foreign, there(theirs), there(real))
		}
		if strings.Contains(out, "kept      "+real) != foreign || strings.Contains(out, "removed   "+real+"\n") == foreign {
			t.Errorf("foreign file %v:\n%s", foreign, out)
		}
		removing, _, _ := strings.Cut(out, "\n")
		if want := real + " itself if nothing else is in it"; !strings.HasPrefix(removing, "removing  ") || !strings.Contains(removing, want) {
			t.Errorf("the first line lacks %q:\n%s", want, out)
		}
	}
}

// The command plain uninstall prints removes what -data would.
func TestUninstallCommandForDataBehindALink(t *testing.T) {
	for _, foreign := range []bool{true, false} {
		_, root := installedTool(t)
		real := filepath.Join(filepath.Dir(root), "disk", "it's shared")
		put(t, filepath.Join(real, "out", "r.md"))
		put(t, filepath.Join(real, "mirrors", "x"))
		theirs := filepath.Join(real, "photos", "cat.jpg")
		if foreign {
			put(t, theirs)
		}
		if err := os.Symlink(real, root); err != nil {
			t.Fatal(err)
		}
		_, out := command("uninstall")
		_, rest, _ := strings.Cut(out, "To remove them too:\n")
		line, _, _ := strings.Cut(rest, "\n")
		if !strings.Contains(line, "rm -rf ") {
			t.Fatalf("no command:\n%s", out)
		}
		if said, err := exec.Command("/bin/sh", "-c", line).CombinedOutput(); err != nil || len(said) > 0 {
			t.Errorf("foreign file %v: %v, %q from\n%s", foreign, err, said, line)
		}
		if there(root) || there(filepath.Join(real, "out")) || there(filepath.Join(real, "mirrors")) {
			t.Errorf("foreign file %v: the link or the tool's folders are still there after\n%s", foreign, line)
		}
		if there(theirs) != foreign || there(real) != foreign || !there(filepath.Dir(real)) {
			t.Errorf("foreign file %v: it is there %v, its folder %v after\n%s", foreign, there(theirs), there(real), line)
		}
	}
}

// What -data removes is named before anything is, also with -yes.
func TestUninstallNamesTheDataFirst(t *testing.T) {
	_, root := installedTool(t)
	put(t, filepath.Join(root, "out", "r.md"))
	var saw []bool
	w := writerFunc(func(p []byte) (int, error) {
		if strings.Contains(string(p), root) {
			saw = append(saw, there(filepath.Join(root, "out", "r.md")))
		}
		return len(p), nil
	})
	if code := run(context.Background(), []string{"uninstall", "-data", "-yes"}, w, w); code != 0 {
		t.Errorf("code %d", code)
	}
	if len(saw) == 0 || !saw[0] {
		t.Errorf("the folder was gone before it was named: %v", saw)
	}

	// The question names the three folders of a link.
	_, root = installedTool(t)
	real := filepath.Join(filepath.Dir(root), "shared")
	put(t, filepath.Join(real, "out", "r.md"))
	if err := os.Symlink(real, root); err != nil {
		t.Fatal(err)
	}
	answer(t, true, "n\n")
	_, out := command("uninstall", "-data")
	question, _, _ := strings.Cut(out, "[y/N]")
	for _, want := range []string{root, real, "out, work and mirrors", real + " itself if nothing else is in it"} {
		if !strings.Contains(question, want) {
			t.Errorf("the question lacks %q:\n%s", want, out)
		}
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// Whatever cannot be removed, the tool can be run again.
func TestUninstallFails(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root may write anywhere")
	}
	for name, readOnly := range map[string]func(bin, root string) string{
		"the folder of the binary": func(bin, _ string) string { return filepath.Dir(bin) },
		"the data":                 func(_, root string) string { return filepath.Join(root, "out") },
	} {
		t.Run(name, func(t *testing.T) {
			bin, root := installedTool(t)
			put(t, filepath.Join(root, "out", "r.md"))
			dir := readOnly(bin, root)
			if err := os.Chmod(dir, 0o555); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(dir, 0o755) })
			code, out := command("uninstall", "-data", "-yes")
			if code != 1 || !there(bin) || !there(filepath.Join(root, "out", "r.md")) || !strings.Contains(out, "error: ") || strings.Contains(out, "sudo") {
				t.Errorf("code %d, binary there %v:\n%s", code, there(bin), out)
			}
		})
	}
}
