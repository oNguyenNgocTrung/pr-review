package main

import (
	"strings"
	"testing"

	prreview "github.com/oNguyenNgocTrung/pr-review"
)

func TestNewer(t *testing.T) {
	// In the order of https://semver.org, each newer than the one before.
	order := []string{"v0.9.10", "v1.0.0-2", "v1.0.0-10", "v1.0.0-alpha", "v1.0.0-alpha.1", "v1.0.0-alpha.beta", "v1.0.0-rc.2", "v1.0.0-rc.11", "v1.0.0", "v1.0.1", "v1.2.0", "v1.10.0", "v2.0.0"}
	for i, a := range order {
		for j, b := range order {
			if got := newer(a, b); got != (i > j) {
				t.Errorf("newer(%s, %s) = %v", a, b, got)
			}
		}
	}
}

// Both read the releases from the same address.
func TestInstallerDownloadBase(t *testing.T) {
	if !strings.Contains(prreview.Installer, "{PR_REVIEW_DOWNLOAD_BASE:-"+defaultDownloadBase+"}") {
		t.Errorf("install.sh does not download from %s", defaultDownloadBase)
	}
}
