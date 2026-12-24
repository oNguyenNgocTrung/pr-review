package main

import (
	"io"
	"os"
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

// A storage folder that is a link: what it leads to holds the data.
func TestUninstallDataBehindALink(t *testing.T) {
	bin, root := installedTool(t)
	real := filepath.Join(filepath.Dir(root), "disk", "data")
	put(t, filepath.Join(real, "out", "r.md"))
	if err := os.Symlink(real, root); err != nil {
		t.Fatal(err)
	}
	if code, out := command("uninstall", "-data", "-yes"); code != 0 || there(bin) || there(root) || there(real) || !there(filepath.Dir(real)) || !strings.Contains(out, real) {
		t.Errorf("code %d:\n%s", code, out)
	}
}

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
