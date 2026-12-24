package main

import (
	"context"
	"fmt"
	"io"
	"runtime/debug"
	"strings"
)

// version is the tag of a released binary. scripts/build-release.sh sets it.
var version string

func versionCmd(_ context.Context, args []string, stdout, stderr io.Writer) int {
	if code, ok := newFlags("version", stdout, stderr).parseNoArguments(args); !ok {
		return code
	}
	fmt.Fprintln(stdout, versionText())
	return 0
}

// readBuildInfo is replaced by tests.
var readBuildInfo = debug.ReadBuildInfo

// versionText is the released version, the module version of a binary made by
// go install <module>@<version>, or dev.
func versionText() string {
	if version != "" {
		return version
	}
	info, ok := readBuildInfo()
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
