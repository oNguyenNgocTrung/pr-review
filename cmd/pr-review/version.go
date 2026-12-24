package main

import (
	"fmt"
	"io"
	"runtime/debug"
	"strings"
)

// version is the tag of a released binary. scripts/build-release.sh sets it.
var version string

func versionCmd(args []string, stdout, stderr io.Writer) int {
	fs := newFlags("version", stderr)
	if err := fs.Parse(args); err != nil {
		return 1
	}
	if fs.NArg() > 0 {
		return bad(stderr, "version takes no arguments")
	}
	fmt.Fprintln(stdout, versionText())
	return 0
}

// versionText is the released version, the module version of a binary made by
// go install <module>@<version>, or dev.
func versionText() string {
	if version != "" {
		return version
	}
	info, ok := debug.ReadBuildInfo()
	if !ok || !strings.HasPrefix(info.Main.Version, "v") { // "" or "(devel)"
		return "dev"
	}
	// A build in a clone has a version too, made from the commit; only such a
	// build records its version control.
	for _, s := range info.Settings {
		if s.Key == "vcs" {
			return "dev"
		}
	}
	return info.Main.Version
}
