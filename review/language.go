package review

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// AutoLanguage is the setting that leaves the Review language to the pull
// request: the hunt call writes in the language of its title and description.
const AutoLanguage = "auto"

// fallbackLanguage is what a Round with AutoLanguage uses when the hunt call
// names no usable language.
const fallbackLanguage = "English"

// maxLanguageChars is the most characters of a language name or code.
const maxLanguageChars = 40

// languageRule says what CheckLanguage accepts.
const languageRule = "must be auto or the name or code of a language: 1 to 40 letters, spaces and hyphens"

// LanguageSource says what decided the setting of the Review language.
type LanguageSource string

const (
	LanguageFromFlag       LanguageSource = "flag"
	LanguageFromRepository LanguageSource = "repository file"
	LanguageFromVariable   LanguageSource = "variable"
	LanguageFromDefault    LanguageSource = "auto" // no source set one
)

// LanguageInput is what the person running the tool asked for: the raw values
// of the -lang flag and the PR_REVIEW_LANG variable, "" when not given.
type LanguageInput struct {
	Flag, Variable string
}

// FileLanguage is language: in the reviewed repository's
// .github/pr-review.yml at the base commit. Value is "" when the file or the
// key is absent. Problem says why it could not be read; Value is then ignored.
type FileLanguage struct {
	Value   string `json:"value,omitempty"`
	Problem string `json:"problem,omitempty"`
}

// LanguageSetting is a resolved setting: AutoLanguage or a language, and what
// decided it.
type LanguageSetting struct {
	Value  string
	Source LanguageSource
}

// ReviewLanguage is the Review language of a finished Round. Its String is
// the text to print for the user.
type ReviewLanguage struct {
	// Used is the language the Review is written in; "" when the Round was
	// skipped before AutoLanguage was settled.
	Used    string         `json:"used"`
	Setting string         `json:"setting"` // AutoLanguage or a language
	Source  LanguageSource `json:"source"`
	// Fallback is set when the hunt call named no usable language under
	// AutoLanguage, so Used is English.
	Fallback bool `json:"fallback,omitempty"`
	// File is what the reviewed repository's file held, so that a saved
	// result can be compared with a later setting.
	File FileLanguage `json:"file"`
}

// String is like "Vietnamese (auto: from the pull request)" or
// "vi (from -lang)".
func (l ReviewLanguage) String() string {
	from := map[LanguageSource]string{LanguageFromFlag: "-lang", LanguageFromRepository: companionConfigPath,
		LanguageFromVariable: "PR_REVIEW_LANG"}[l.Source]
	if l.Setting != AutoLanguage {
		return l.Setting + " (from " + from + ")"
	}
	auto := AutoLanguage
	if from != "" {
		auto += ", set by " + from
	}
	switch {
	case l.Used == "":
		return auto
	case l.Fallback:
		return l.Used + " (" + auto + ": the review named no usable language)"
	}
	return l.Used + " (" + auto + ": from the pull request)"
}

// CheckLanguage returns an error unless s is AutoLanguage, in any letter
// case, or can be the name or code of a language: 1 to 40 characters, all
// letters of any script (with their combining marks), spaces or hyphens, at
// least one of them a letter. Spaces around s do not count.
func CheckLanguage(s string) error {
	t := strings.Trim(s, " ")
	ok := utf8.ValidString(t) && utf8.RuneCountInString(t) <= maxLanguageChars && strings.ContainsFunc(t, unicode.IsLetter)
	for _, r := range t {
		ok = ok && (unicode.IsLetter(r) || unicode.IsMark(r) || r == ' ' || r == '-')
	}
	if !ok {
		return fmt.Errorf("language %.60q %s", s, languageRule)
	}
	return nil
}

// ResolveLanguage picks the setting of the Review language. The first source
// that gives one wins: the flag, the repository's file, the variable;
// otherwise it is AutoLanguage. AutoLanguage given by a source is a setting
// like any other. A bad flag or variable is an error, even when another
// source would decide. A bad file is passed over; problem says what is wrong
// with it, whichever source decides.
func ResolveLanguage(in LanguageInput, file FileLanguage) (set LanguageSetting, problem string, err error) {
	if in.Flag != "" {
		if err := CheckLanguage(in.Flag); err != nil {
			return LanguageSetting{}, "", fmt.Errorf("-lang: %w", err)
		}
	}
	if in.Variable != "" {
		if err := CheckLanguage(in.Variable); err != nil {
			return LanguageSetting{}, "", fmt.Errorf("PR_REVIEW_LANG: %w", err)
		}
	}
	problem, value := file.Problem, file.Value
	if problem == "" && value != "" && CheckLanguage(value) != nil {
		problem = companionConfigPath + ": language " + languageRule
	}
	if problem != "" {
		value = ""
	}
	for _, s := range []LanguageSetting{
		{in.Flag, LanguageFromFlag}, {value, LanguageFromRepository}, {in.Variable, LanguageFromVariable},
		{AutoLanguage, LanguageFromDefault},
	} {
		if s.Value == "" {
			continue
		}
		s.Value = strings.Trim(s.Value, " ")
		if strings.EqualFold(s.Value, AutoLanguage) {
			s.Value = AutoLanguage
		}
		return s, problem, nil
	}
	return LanguageSetting{}, problem, errors.New("review: no language") // not reached
}

// parseConfigLanguage reads language: from a .github/pr-review.yml file. A
// problem of the whole file (see configMapping), a value that is not a
// non-empty string, or the key given twice is a Problem. A null value counts
// as absent.
func parseConfigLanguage(b []byte) FileLanguage {
	top, problem := configMapping(b)
	if top == nil {
		return FileLanguage{Problem: problem}
	}
	var out FileLanguage
	seen := false
	for i := 0; i+1 < len(top.Content); i += 2 {
		v := top.Content[i+1]
		switch {
		case top.Content[i].Value != "language":
			continue
		case seen:
			return FileLanguage{Problem: companionConfigPath + ": language is given twice"}
		case v.Kind == yaml.ScalarNode && v.Tag == "!!null":
		case v.Kind != yaml.ScalarNode || v.Tag != "!!str" || v.Value == "":
			out.Problem = companionConfigPath + ": language " + languageRule
		default:
			out.Value = v.Value
		}
		seen = true
	}
	return out
}

// usedLanguage is the Review language of a Round with the setting set, whose
// hunt call says it wrote in answered. A fixed setting is used as it is.
// Under AutoLanguage the answer counts only when it passes CheckLanguage and
// names a language; otherwise the Round uses English and warning says so.
func usedLanguage(set LanguageSetting, file FileLanguage, answered string) (l ReviewLanguage, warning string) {
	l = ReviewLanguage{Used: set.Value, Setting: set.Value, Source: set.Source, File: file}
	if set.Value != AutoLanguage {
		return l, ""
	}
	l.Used = strings.Trim(answered, " ")
	if CheckLanguage(l.Used) != nil || strings.EqualFold(l.Used, AutoLanguage) {
		l.Used, l.Fallback = fallbackLanguage, true
		return l, fmt.Sprintf("the hunt named no usable language (%.60q): using %s", answered, fallbackLanguage)
	}
	return l, ""
}
