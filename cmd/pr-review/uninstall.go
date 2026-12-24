package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

// stdin and stdinIsTerminal are replaced by tests.
var (
	stdin           io.Reader = os.Stdin
	stdinIsTerminal           = func() bool { return isTerminal(os.Stdin) }
)

// isTerminal asks for the size of the window, which only a terminal has: the
// mode of the file would not do, since /dev/null is a device too.
func isTerminal(f *os.File) bool {
	var size [4]uint16
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&size)))
	return errno == 0
}

// otherFolders is what uninstall cannot know.
const otherFolders = "Folders that run was given with -out, -work or -mirror are not known here: they stay."

// uninstallCmd removes the running binary, and with -data the storage folder
// first, so that a failure leaves a tool that can be run again.
func uninstallCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := newFlags("uninstall", stdout, stderr)
	data := flags.Bool("data", false, "also remove ~/.pr-review: saved Reviews, Transcripts and Mirrors")
	yes := flags.Bool("yes", false, "do not ask before -data removes them")
	if code, ok := flags.parseNoArguments(args); !ok {
		return code
	}
	exe, err := runningBinary()
	if err != nil {
		return fail(stderr, err)
	}
	link := linkTo(exe)
	if err := checkFolder(filepath.Dir(exe)); err != nil {
		return fail(stderr, err)
	}
	if *data && !*yes && !stdinIsTerminal() {
		return fail(stderr, errors.New("-data asks first, and there is no terminal to ask on: add -yes to remove the data without a question. Nothing was removed"))
	}
	root, real, err := storageFolder()
	if err != nil && *data {
		return fail(stderr, fmt.Errorf("%w. Nothing was removed", err))
	}

	if *data && root != "" && real != "" {
		if !*yes {
			agreed, err := agree(ctx, stdout, root, real)
			if err != nil {
				return fail(stderr, fmt.Errorf("%w. Nothing was removed", err))
			}
			if !agreed {
				fmt.Fprintln(stdout, "Nothing was removed.")
				return 1
			}
		}
		if err := removeStorage(root, real); err != nil {
			return fail(stderr, fmt.Errorf("%w. This pr-review is still installed", err))
		}
		fmt.Fprintf(stdout, "removed   %s\n", folderText(root, real))
	}
	if err := os.Remove(exe); err != nil && !errors.Is(err, fs.ErrNotExist) { // it may have been in the folder
		return fail(stderr, fmt.Errorf("cannot remove this pr-review: %w", err))
	}
	fmt.Fprintf(stdout, "removed   %s\n", exe)

	switch {
	case err != nil: // no home folder, or something else in the way
		fmt.Fprintf(stdout, "\nWhat Rounds saved was not looked at: %v.\n", err)
	case real == "":
		fmt.Fprintf(stdout, "\nThere was no folder %s, where Rounds save their files.\n", root)
	case !*data:
		fmt.Fprintf(stdout, "kept      %s, where Rounds saved their files. To remove it too:\n          rm -rf %s\n", folderText(root, real), shellWords(root, real))
	}
	fmt.Fprintln(stdout, otherFolders)
	if link != "" {
		fmt.Fprintf(stdout, "%s is a link that now leads nowhere: remove it yourself.\n", link)
	}
	fmt.Fprintf(stdout, "If you added %s to PATH in a startup file of your shell, that line is yours to remove.\n", filepath.Dir(exe))
	return 0
}

// linkTo is a link the user runs exe through, "" when there is none.
func linkTo(exe string) string {
	started, _ := executable()
	onPath, _ := exec.LookPath("pr-review")
	for _, p := range []string{started, onPath} {
		if fi, err := os.Lstat(p); err == nil && fi.Mode()&fs.ModeSymlink != 0 && sameFile(p, exe) {
			return p
		}
	}
	return ""
}

// storageFolder is the default folder Rounds keep their files in, and the real
// one when that is a link. real is "" when there is none.
func storageFolder() (root, real string, err error) {
	var s storage
	if root, err = s.placeDefaults(); err != nil {
		return "", "", err
	}
	if _, err := os.Lstat(root); errors.Is(err, fs.ErrNotExist) {
		return root, "", nil
	}
	if real, err = filepath.EvalSymlinks(root); err != nil {
		return root, "", err
	}
	if fi, err := os.Stat(real); err != nil || !fi.IsDir() {
		return root, "", fmt.Errorf("%s is not a folder", root)
	}
	if fi, err := os.Lstat(root); err == nil && fi.Mode()&fs.ModeSymlink == 0 {
		real = root // a link further up is not part of it
	}
	return root, real, nil
}

func folderText(root, real string) string {
	if real != root {
		return root + " (a link to " + real + ")"
	}
	return root
}

// agree says what is lost with the storage folder and asks. Only yes is yes.
func agree(ctx context.Context, stdout io.Writer, root, real string) (bool, error) {
	fmt.Fprintf(stdout, `This removes %s, and in it:
  - the saved Reviews and the Transcripts,
  - the *.posted.json files, which later Rounds of open pull requests need,
  - the Mirrors, which the next Round would fetch again.
A Round running now would fail, and this tool cannot tell whether one is.
%s

Remove it, and pr-review? [y/N] `, folderText(root, real), otherFolders)
	answer := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(stdin).ReadString('\n')
		answer <- line
	}()
	select {
	case <-ctx.Done(): // Ctrl-C
		fmt.Fprintln(stdout)
		return false, ctx.Err()
	case line := <-answer:
		line = strings.ToLower(strings.TrimSpace(line))
		return line == "y" || line == "yes", nil
	}
}

func removeStorage(root, real string) error {
	if err := os.RemoveAll(real); err != nil {
		return fmt.Errorf("cannot remove all of %s: %w", real, err)
	}
	if real != root {
		return os.Remove(root)
	}
	return nil
}

// shellWords is root, and real when it is another folder, as a shell reads them.
func shellWords(root, real string) string {
	isPlain := func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-", r)
	}
	words := []string{root}
	if real != root {
		words = append(words, real)
	}
	for i, w := range words {
		if strings.ContainsFunc(w, func(r rune) bool { return !isPlain(r) }) {
			words[i] = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
		}
	}
	return strings.Join(words, " ")
}
