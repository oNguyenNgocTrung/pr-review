package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// defaultDownloadBase is where the releases are, as in install.sh.
const defaultDownloadBase = "https://github.com/oNguyenNgocTrung/pr-review/releases"

// downloadBase is PR_REVIEW_DOWNLOAD_BASE, or the releases of this tool.
func downloadBase() string {
	return strings.TrimRight(env("PR_REVIEW_DOWNLOAD_BASE", defaultDownloadBase), "/")
}

// releaseRe is the tag of a release: vX.Y.Z or vX.Y.Z-<pre-release>.
var releaseRe = regexp.MustCompile(`^v(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z]+(?:[.-][0-9A-Za-z]+)*))?$`)

// releasedVersion is the release this binary is; ok is false for a build that
// is none.
func releasedVersion() (v string, ok bool) {
	return version, releaseRe.MatchString(version)
}

// latestRelease asks the download base for the version of the latest release.
func latestRelease(ctx context.Context) (string, error) {
	url := downloadBase() + "/latest/download/version.txt"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", fmt.Errorf("cannot look for the latest release: %w", err)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// As curl in install.sh, for a folder.
	transport.RegisterProtocol("file", http.NewFileTransport(http.Dir("/")))
	resp, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		return "", fmt.Errorf("cannot look for the latest release: %w", err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return "", errors.New("no release yet at " + downloadBase())
	default:
		return "", fmt.Errorf("cannot look for the latest release: %s answered %s", url, resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 200))
	if err != nil {
		return "", fmt.Errorf("cannot look for the latest release: %w", err)
	}
	v := strings.TrimSpace(string(b))
	if !releaseRe.MatchString(v) {
		return "", fmt.Errorf("cannot look for the latest release: %s holds no version", url)
	}
	return v, nil
}

// newer reports whether release a comes after release b, in the order of
// semantic versions.
func newer(a, b string) bool {
	ma, mb := releaseRe.FindStringSubmatch(a), releaseRe.FindStringSubmatch(b)
	if ma == nil || mb == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		if c := compareIdentifiers(ma[i], mb[i]); c != 0 {
			return c > 0
		}
	}
	if ma[4] == "" || mb[4] == "" {
		return ma[4] == "" && mb[4] != "" // a pre-release comes before its release
	}
	pa, pb := strings.Split(ma[4], "."), strings.Split(mb[4], ".")
	for i := 0; i < len(pa) && i < len(pb); i++ {
		if c := compareIdentifiers(pa[i], pb[i]); c != 0 {
			return c > 0
		}
	}
	return len(pa) > len(pb)
}

// compareIdentifiers orders two parts of a version: numbers by value and before
// words, words by their characters.
func compareIdentifiers(a, b string) int {
	na, errA := strconv.Atoi(a)
	nb, errB := strconv.Atoi(b)
	switch {
	case errA == nil && errB == nil:
		return na - nb
	case errA == nil:
		return -1
	case errB == nil:
		return 1
	}
	return strings.Compare(a, b)
}

// isOut says that latest is newer than have.
func isOut(latest, have string) string {
	return fmt.Sprintf("%s is out, you have %s: pr-review update", latest, have)
}
