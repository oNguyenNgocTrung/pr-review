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

// settings is what the environment sets for a Round. Only GH_TOKEN is read
// elsewhere (see githubToken): cases needs it and none of these.
type settings struct {
	claudeBin         string   // CLAUDE_BIN, "" when not set
	repos             []string // PR_REVIEW_REPOS
	companions        []review.CompanionSpec
	minFreeBytes      uint64          // PR_REVIEW_MIN_FREE_MB, default 2048; 0 when it is wrong
	verifyConcurrency int             // PR_REVIEW_VERIFY_CONCURRENCY, 0 (the default) or 1 to 12
	language          review.Language // PR_REVIEW_LANG, empty when not set
	pausePercent      float64         // USAGE_PAUSE_PERCENT
	promptsDir        string          // PR_REVIEW_PROMPTS_DIR, "" for the built-in prompts
	models            review.Models   // PR_REVIEW_MODEL_HUNT, PR_REVIEW_MODEL_VERIFY
}

// settingError is an environment variable with a value a Round refuses.
type settingError struct {
	variable string
	error
}

// settingErrors has one line for each wrong setting.
type settingErrors []settingError

func (e settingErrors) Error() string {
	lines := make([]string, len(e))
	for i, s := range e {
		lines[i] = s.Error()
	}
	return strings.Join(lines, "\n")
}

// readSettings reads and checks every setting. The error is a settingErrors
// that holds all that are wrong; the others are still set.
func readSettings() (settings, error) {
	s := settings{
		claudeBin:  env("CLAUDE_BIN", ""),
		repos:      names(os.Getenv("PR_REVIEW_REPOS")),
		promptsDir: env("PR_REVIEW_PROMPTS_DIR", ""),
		models: review.Models{
			Hunt:   env("PR_REVIEW_MODEL_HUNT", review.DefaultModels.Hunt),
			Verify: env("PR_REVIEW_MODEL_VERIFY", review.DefaultModels.Verify),
		},
	}
	var wrong settingErrors
	check := func(variable string, err error) {
		if err != nil {
			wrong = append(wrong, settingError{variable, err})
		}
	}
	var err error
	s.companions, err = envCompanions()
	check("PR_REVIEW_COMPANIONS", err)
	s.minFreeBytes, err = minFreeBytes()
	check("PR_REVIEW_MIN_FREE_MB", err)
	s.verifyConcurrency, err = verifyConcurrency()
	check("PR_REVIEW_VERIFY_CONCURRENCY", err)
	s.language, err = envLanguage()
	check("PR_REVIEW_LANG", err)
	s.pausePercent, err = usagePausePercent()
	check("USAGE_PAUSE_PERCENT", err)
	check("PR_REVIEW_PROMPTS_DIR", review.CheckPrompts(s.promptsDir))
	if wrong != nil {
		return s, wrong
	}
	return s, nil
}

// allowed are the repositories a review of owner/repo may fetch: that one,
// then those of PR_REVIEW_REPOS (comma-separated owner/repo or owner/*).
func (s settings) allowed(owner, repo string) review.Allow {
	return append(review.Allow{owner + "/" + repo}, s.repos...)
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

// envLanguage reads PR_REVIEW_LANG; a blank one is not set.
func envLanguage() (review.Language, error) {
	v := os.Getenv("PR_REVIEW_LANG")
	if strings.TrimSpace(v) == "" {
		return review.Language{}, nil
	}
	l, err := review.ParseLanguage(v)
	if err != nil {
		return review.Language{}, fmt.Errorf("PR_REVIEW_LANG: %w", err)
	}
	return l, nil
}

// languageChoice is what -lang (given when flagSet) and PR_REVIEW_LANG, read
// as variable, ask for: the flag comes before the reviewed repository's file,
// the variable after it. -lang given but blank is an error.
func languageChoice(flag string, flagSet bool, variable review.Language) (c review.LanguageChoice, err error) {
	c.Default = variable
	if flagSet {
		if c.Override, err = review.ParseLanguage(flag); err != nil {
			return c, fmt.Errorf("-lang: %w", err)
		}
	}
	return c, nil
}

// languageText is what the language line prints, like
// "Vietnamese (auto: from the pull request)" or "vi (from -lang)".
func languageText(l review.ReviewLanguage) string {
	from := map[review.LanguageSource]string{review.LanguageFromOverride: "-lang",
		review.LanguageFromRepository: ".github/pr-review.yml", review.LanguageFromDefault: "PR_REVIEW_LANG"}[l.Source]
	if l.Setting != review.AutoLanguage {
		return l.Setting + " (from " + from + ")"
	}
	auto := review.AutoLanguage
	if from != "" {
		auto += ", set by " + from
	}
	switch {
	case l.Used == "":
		return auto // a skipped Round
	case l.Fallback:
		return l.Used + " (" + auto + ": the review named no usable language)"
	}
	return l.Used + " (" + auto + ": from the pull request)"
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
