// Package vocab counts the words an agent uses across its answers, so a word
// it suddenly keeps repeating can be told from one it always uses.
//
// A word is counted once per answer it appears in (document frequency), so
// one long answer does not outweigh many short ones.
package vocab

import (
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	codeBlockRe = regexp.MustCompile("(?s)```.*?```")
	inlineRe    = regexp.MustCompile("`[^`\n]*`")
	urlRe       = regexp.MustCompile(`(?i)\bhttps?://\S+`)
	pathRe      = regexp.MustCompile(`(?:[A-Za-z]:)?(?:[~.]?[\\/][^\s]+|[\w.-]+/[\w./-]+)`)
)

// koSuffixes are Korean endings and particles taken off the end of a word,
// longest first, so "확인합니다", "확인했다" and "확인을" count as one word.
var koSuffixes = func() []string {
	s := []string{
		"하겠습니다", "했습니다", "합니다", "입니다", "됩니다", "됐습니다", "습니다", "니다",
		"했다", "한다", "하고", "하는", "하면", "해서", "해야", "하지", "했고", "했던", "하여", "해도",
		"됐다", "된다", "되는", "되면", "되어", "됐고",
		"에서", "으로", "에게", "까지", "부터", "보다", "처럼", "이다", "이고", "이라", "에는", "에도", "으면", "하게", "이나", "라도",
		"은", "는", "이", "가", "을", "를", "에", "의", "도", "로", "와", "과", "만", "요", "다", "고", "며", "면",
	}
	sort.SliceStable(s, func(i, j int) bool { return utf8.RuneCountInString(s[i]) > utf8.RuneCountInString(s[j]) })
	return s
}()

// enStop are English function words, too common to say anything.
var enStop = map[string]bool{"the": true, "and": true, "for": true, "that": true, "this": true, "with": true, "are": true, "was": true, "not": true,
	"but": true, "you": true, "your": true, "have": true, "has": true, "from": true, "can": true, "will": true, "its": true, "it's": true,
	"there": true, "which": true, "what": true, "when": true, "then": true, "than": true, "into": true, "also": true, "only": true}

// koStop are Korean words that only carry grammar or connect sentences, too
// common in every text to say anything about a habit.
var koStop = map[string]bool{"있습": true, "없습": true, "한다": true, "있다": true, "없다": true, "하는": true, "때문": true, "경우": true, "그리고": true, "하지만": true,
	"그래서": true, "그런데": true, "반면": true, "지금": true, "이번": true, "같은": true, "위해": true, "대한": true, "통해": true, "따라": true, "모든": true, "모두": true}

// Stem is the counting key of one word: Korean endings and particles
// removed, English lower-cased. "" means the word is not counted: code, an
// identifier, a number, a function word or a fragment shorter than two
// letters.
func Stem(w string) string {
	w = strings.Trim(w, ".,:;!?\"'()[]{}<>“”‘’「」…·-")
	if w == "" {
		return ""
	}
	hangul, ascii := 0, 0
	for _, r := range w {
		switch {
		case unicode.Is(unicode.Hangul, r):
			hangul++
		case r < utf8.RuneSelf && unicode.IsLetter(r):
			ascii++
		case r == '_' || unicode.IsDigit(r):
			return "" // an identifier or a number
		}
	}
	if hangul > 0 && ascii > 0 {
		return "" // a mixed token is a name
	}
	if hangul > 0 {
		for _, sfx := range koSuffixes {
			if strings.HasSuffix(w, sfx) && utf8.RuneCountInString(w)-utf8.RuneCountInString(sfx) >= 2 {
				w = strings.TrimSuffix(w, sfx)
				break
			}
		}
		if utf8.RuneCountInString(w) < 2 || koStop[w] {
			return ""
		}
		return w
	}
	if ascii < 3 {
		return ""
	}
	for i, r := range w {
		if i > 0 && unicode.IsUpper(r) {
			return "" // camelCase is an identifier
		}
	}
	w = strings.ToLower(w)
	if enStop[w] {
		return ""
	}
	return w
}

// Prose is the part of an answer that is the agent's own wording: code
// blocks, inline code, links and paths are taken out.
func Prose(text string) string {
	text = codeBlockRe.ReplaceAllString(text, " ")
	text = inlineRe.ReplaceAllString(text, " ")
	text = urlRe.ReplaceAllString(text, " ")
	return pathRe.ReplaceAllString(text, " ")
}

// Words returns the counted words of an answer, each once, with the surface
// form seen for each stem.
func Words(text string) map[string]string {
	out := map[string]string{}
	for _, w := range strings.FieldsFunc(Prose(text), func(r rune) bool {
		return unicode.IsSpace(r) || r == '/' || r == '|' || r == '=' || r == '*' || r == '#' || r == '+'
	}) {
		if s := Stem(w); s != "" {
			if _, ok := out[s]; !ok {
				out[s] = strings.Trim(w, ".,:;!?\"'()[]{}<>“”‘’「」…·-")
			}
		}
	}
	return out
}
