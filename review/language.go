package review

import (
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

// languageRule says what ParseLanguage accepts.
const languageRule = "must be auto or the name or code of a language: 1 to 40 letters, spaces and hyphens"

// Language is a checked setting: AutoLanguage, or what can be the name or code
// of a language. Only ParseLanguage makes one; the zero Language is none.
type Language struct{ s string }

func (l Language) String() string { return l.s }

// ParseLanguage checks s: AutoLanguage, in any letter case, or 1 to 40
// characters, all letters of any script (with their combining marks), spaces
// or hyphens, at least one of them a letter. Spaces around s are dropped.
func ParseLanguage(s string) (Language, error) {
	t := strings.Trim(s, " ")
	ok := utf8.ValidString(t) && utf8.RuneCountInString(t) <= maxLanguageChars && strings.ContainsFunc(t, unicode.IsLetter)
	for _, r := range t {
		ok = ok && (unicode.IsLetter(r) || unicode.IsMark(r) || r == ' ' || r == '-')
	}
	if !ok {
		return Language{}, fmt.Errorf("language %.60q %s", s, languageRule)
	}
	if strings.EqualFold(t, AutoLanguage) {
		t = AutoLanguage
	}
	return Language{t}, nil
}

// LanguageChoice is what the caller asks for, around what the reviewed
// repository's file says: Override comes before the file, Default after it.
// A zero Language leaves its slot empty.
type LanguageChoice struct {
	Override, Default Language
}

// LanguageSource says what decided the setting of the Review language.
type LanguageSource string

const (
	LanguageFromOverride   LanguageSource = "override" // LanguageChoice.Override
	LanguageFromRepository LanguageSource = "repository file"
	LanguageFromDefault    LanguageSource = "default" // LanguageChoice.Default
	LanguageUnset          LanguageSource = "unset"   // none did: AutoLanguage
)

// FileLanguage is language: in the reviewed repository's
// .github/pr-review.yml at the base commit. Value is "" when the file or the
// key is absent. Problem says why it could not be read; Value is then ignored.
type FileLanguage struct {
	Value   string `json:"value,omitempty"`
	Problem string `json:"problem,omitempty"`
}

// LanguageSetting is a resolved setting and what decided it.
type LanguageSetting struct {
	Value  Language
	Source LanguageSource
}

// ReviewLanguage is the Review language of a finished Round.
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

// ResolveLanguage picks the setting of the Review language: the first given
// of choice.Override, the repository's file and choice.Default, otherwise
// AutoLanguage. AutoLanguage given by one of them is a setting like any
// other. A bad file is passed over; problem says what is wrong with it,
// whichever decides.
func ResolveLanguage(choice LanguageChoice, file FileLanguage) (set LanguageSetting, problem string) {
	var inFile Language
	problem = file.Problem
	if problem == "" && file.Value != "" {
		var err error
		if inFile, err = ParseLanguage(file.Value); err != nil {
			problem = companionConfigPath + ": language " + languageRule
		}
	}
	for _, s := range []LanguageSetting{{choice.Override, LanguageFromOverride}, {inFile, LanguageFromRepository},
		{choice.Default, LanguageFromDefault}} {
		if s.Value != (Language{}) {
			return s, problem
		}
	}
	return LanguageSetting{Language{AutoLanguage}, LanguageUnset}, problem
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
// Under AutoLanguage the answer counts only when ParseLanguage accepts it and
// it names a language; otherwise the Round uses English and warning says so.
func usedLanguage(set LanguageSetting, file FileLanguage, answered string) (l ReviewLanguage, warning string) {
	setting := set.Value.String()
	l = ReviewLanguage{Used: setting, Setting: setting, Source: set.Source, File: file}
	if setting != AutoLanguage {
		return l, ""
	}
	named, err := ParseLanguage(answered)
	if err != nil || named.String() == AutoLanguage {
		l.Used, l.Fallback = fallbackLanguage, true
		return l, fmt.Sprintf("the hunt named no usable language (%.60q): using %s", answered, fallbackLanguage)
	}
	l.Used = named.String()
	return l, ""
}
