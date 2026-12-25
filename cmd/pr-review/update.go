package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	prreview "github.com/oNguyenNgocTrung/pr-review"
)

// latestTimeout is how long update waits for the version of the latest release.
const latestTimeout = 15 * time.Second

// executable is replaced by tests.
var executable = os.Executable

// runningBinary is the real file of the binary that runs, behind any link.
func runningBinary() (string, error) {
	exe, err := executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		return "", fmt.Errorf("cannot find the file of this pr-review: %w", err)
	}
	return exe, nil
}

// checkFolder fails when the user may not replace or remove a file of dir.
func checkFolder(dir string) error {
	const writeAndSearch = 0x2 | 0x1
	if err := syscall.Access(dir, writeAndSearch); err != nil {
		return fmt.Errorf("cannot write to %s, the folder of this pr-review (%w)", dir, err)
	}
	return nil
}

// updateCmd replaces the running binary with a release, by running the
// embedded install.sh.
func updateCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("update", stdout, stderr)
	check := fs.Bool("check", false, "only say whether a newer release is out")
	wanted := fs.String("version", "", "install the release `<tag>`, such as v0.1.0, also an older one (default: the latest)")
	if code, ok := fs.parseNoArguments(args); !ok {
		return code
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	switch {
	case set["version"] && *check:
		return fs.bad("-check is about the latest release: leave out -version")
	case set["version"] && !releaseRe.MatchString(*wanted):
		return fs.bad(fmt.Sprintf("-version must be the tag of a release, such as v0.1.0, not %q", *wanted))
	}
	have, ok := releasedVersion()
	if !ok {
		return fail(stderr, notARelease())
	}

	want := *wanted
	if want == "" {
		latestCtx, cancel := context.WithTimeout(ctx, latestTimeout)
		defer cancel()
		latest, err := latestRelease(latestCtx)
		if err != nil {
			return fail(stderr, err)
		}
		if !newer(latest, have) {
			text := have + " is the latest release: nothing to update"
			if latest != have {
				text = fmt.Sprintf("you have %s, which is newer than the latest release, %s: nothing to update", have, latest)
			}
			fmt.Fprintln(stdout, text)
			return 0
		}
		if *check {
			fmt.Fprintln(stdout, isOut(latest, have))
			return 0
		}
		want = latest
	}
	if want == have {
		fmt.Fprintf(stdout, "you have %s already: nothing to do\n", have)
		return 0
	}
	got, err := install(ctx, want, stderr)
	if err != nil {
		return fail(stderr, fmt.Errorf("%w; %s is still installed", err, have))
	}
	fmt.Fprintf(stdout, "%s -> %s\n", have, got)
	return 0
}

// notARelease says how to update a build that is not a release.
func notARelease() error {
	const script = "curl -fsSL https://raw.githubusercontent.com/oNguyenNgocTrung/pr-review/main/install.sh | bash"
	how := "in its clone, run git pull and then ./install.sh --from-source"
	if info, ok := readBuildInfo(); ok && version == "" && versionText() != "dev" {
		how = "run go install " + info.Path + "@latest"
	}
	return fmt.Errorf("this pr-review (%s) is not a release, so update cannot replace it: %s. To have a release instead, run %s", versionText(), how, script)
}

// install replaces the running binary with the release want and returns the
// version the new one gives. The installer tells the user what it does on
// stderr.
func install(ctx context.Context, want string, stderr io.Writer) (got string, err error) {
	exe, err := runningBinary()
	if err != nil {
		return "", err
	}
	if err := checkFolder(filepath.Dir(exe)); err != nil {
		return "", err
	}
	for _, program := range []string{"bash", "curl"} {
		if _, err := exec.LookPath(program); err != nil {
			return "", fmt.Errorf("update needs %s, and it was not found", program)
		}
	}
	cmd := exec.CommandContext(ctx, "bash", "-s", "--", "--replace", exe)
	cmd.Stdin = strings.NewReader(prreview.Installer)
	cmd.Env = append(os.Environ(), "PR_REVIEW_VERSION="+want, "PR_REVIEW_DOWNLOAD_BASE="+downloadBase())
	cmd.Stderr = stderr
	// Ctrl-C reaches bash and curl too, and the script removes its temporary
	// folder. A SIGTERM or a hangup to this process alone is passed on to bash as a
	// SIGTERM, which it acts on only once curl has ended: after WaitDelay bash is
	// killed, and the temporary folder may stay. The installed binary is whole
	// either way.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", errors.New("the update failed")
	}
	return strings.TrimSpace(string(out)), nil
}
