package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/oNguyenNgocTrung/pr-review/claude"
	"github.com/oNguyenNgocTrung/pr-review/review"
)

// tuning is what the environment sets for a run.
type tuning struct {
	repos             []string // PR_REVIEW_REPOS
	minFreeBytes      uint64   // PR_REVIEW_MIN_FREE_MB, default 2048
	verifyConcurrency int      // PR_REVIEW_VERIFY_CONCURRENCY, 0 (the default) or 1 to 12
	companions        []review.CompanionSpec
	models            review.Models // PR_REVIEW_MODEL_HUNT, PR_REVIEW_MODEL_VERIFY
}

// loadTuning reads PR_REVIEW_REPOS, PR_REVIEW_MIN_FREE_MB,
// PR_REVIEW_VERIFY_CONCURRENCY, PR_REVIEW_COMPANIONS and the models.
func loadTuning() (tuning, error) {
	t := tuning{repos: names(os.Getenv("PR_REVIEW_REPOS")), models: review.Models{
		Hunt:   env("PR_REVIEW_MODEL_HUNT", review.DefaultModels.Hunt),
		Verify: env("PR_REVIEW_MODEL_VERIFY", review.DefaultModels.Verify),
	}}
	var err error
	if t.companions, err = envCompanions(); err != nil {
		return t, err
	}
	if t.minFreeBytes, err = minFreeBytes(); err != nil {
		return t, err
	}
	if t.verifyConcurrency, err = verifyConcurrency(); err != nil {
		return t, err
	}
	return t, nil
}

// allowed are the repositories a review of owner/repo may fetch: that one,
// then those of PR_REVIEW_REPOS (comma-separated owner/repo or owner/*).
func (t tuning) allowed(owner, repo string) review.Allow {
	return append(review.Allow{owner + "/" + repo}, t.repos...)
}

// minFreeBytes reads PR_REVIEW_MIN_FREE_MB (default 2048): the free space a
// Round needs on the work and mirror file systems.
func minFreeBytes() (uint64, error) {
	mb, err := strconv.ParseUint(env("PR_REVIEW_MIN_FREE_MB", "2048"), 10, 64)
	if err != nil || mb == 0 || mb > 1<<40 {
		return 0, errors.New("PR_REVIEW_MIN_FREE_MB must be a positive number of megabytes")
	}
	return mb << 20, nil
}

// verifyConcurrency reads PR_REVIEW_VERIFY_CONCURRENCY: 0 (the default) when
// unset, else a number from 1 to review.MaxCandidates.
func verifyConcurrency() (int, error) {
	v := strings.TrimSpace(os.Getenv("PR_REVIEW_VERIFY_CONCURRENCY"))
	if v == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > review.MaxCandidates {
		return 0, fmt.Errorf("PR_REVIEW_VERIFY_CONCURRENCY must be a number from 1 to %d", review.MaxCandidates)
	}
	return n, nil
}

// envCompanions reads PR_REVIEW_COMPANIONS: comma-separated
// <owner>/<repo>:<path>.
func envCompanions() ([]review.CompanionSpec, error) {
	var out []review.CompanionSpec
	for _, v := range names(os.Getenv("PR_REVIEW_COMPANIONS")) {
		c, err := review.ParseCompanionFlag(v)
		if err != nil {
			return nil, fmt.Errorf("PR_REVIEW_COMPANIONS: %w", err)
		}
		out = append(out, c)
	}
	return out, nil
}

// usagePausePercent reads USAGE_PAUSE_PERCENT: how much of a Claude usage
// limit may be used before a run stops. 0 turns the check off.
func usagePausePercent() (float64, error) {
	v := os.Getenv("USAGE_PAUSE_PERCENT")
	if v == "" {
		return claude.DefaultPausePercent, nil
	}
	p, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0, fmt.Errorf("USAGE_PAUSE_PERCENT: %w", err)
	}
	if !(p >= 0 && p <= 100) { // also refuses NaN
		return 0, fmt.Errorf("USAGE_PAUSE_PERCENT must be 0..100, got %v", p)
	}
	return p, nil
}

// languageInput is what -lang and PR_REVIEW_LANG ask for, both checked. -lang
// given but empty is an error; PR_REVIEW_LANG empty is not set.
func languageInput(flag string, flagSet bool) (review.LanguageInput, error) {
	in := review.LanguageInput{Flag: flag, Variable: os.Getenv("PR_REVIEW_LANG")}
	if flagSet && flag == "" {
		return in, fmt.Errorf("-lang: %w", review.CheckLanguage(flag))
	}
	_, _, err := review.ResolveLanguage(in, review.FileLanguage{})
	return in, err
}

// names splits a comma-separated list, keeping each entry's letter case.
func names(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func env(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}
