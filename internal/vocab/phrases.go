package vocab

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Phrase is a pair of adjacent words the agent's answers use far more often
// than the user's own longer messages do. Words keep their endings, so a
// sentence shape such as a contrast ("아니라 …") shows where a stem would
// hide it; only the ending that marks politeness is set aside when the two
// sides are compared. Only the pair and its counts are kept.
type Phrase struct {
	Text     string  `json:"text"`
	Answers  int     `json:"answers"`   // answers that use it
	UserMsgs int     `json:"user_msgs"` // long user messages that use it
	Ratio    float64 `json:"ratio"`     // answer rate over user rate
}

// A phrase is a candidate when this many answers use it, at this many times
// the user's rate. A user message counts as the user's own writing from
// UserMinRunes of prose; shorter ones are commands, not prose to compare
// with. With fewer than MinUserMsgs of them there is nothing to compare.
const (
	PhraseMinAnswers = 20
	PhraseMinRatio   = 5.0
	UserMinRunes     = 200
	MinUserMsgs      = 30
	phraseMax        = 10
	phraseWords      = 300     // words read per text
	phrasePrune      = 400_000 // pairs kept in memory before rare ones go
)

// PhraseCounter counts adjacent word pairs per text, once per text.
type PhraseCounter struct {
	Texts int
	df    map[string]int
	// surface is the first written form of each counted pair
	surface map[string]string
}

// registerEndings are sentence endings that only mark how polite a
// sentence is. The answers are written in the polite style and a user's
// messages mostly are not, so "수 있습니다" and "수 있다" are one pair:
// without this, every polite ending reads as the agent's habit.
var registerEndings = []string{"었습니다", "았습니다", "였습니다", "했습니다", "합니다", "됩니다", "입니다", "습니다", "니다", "이에요", "예요", "해요", "어요", "아요", "세요", "에요", "었다", "았다", "였다", "했다", "한다", "된다", "이다", "는다", "다", "요"}

// neutral is a word without its politeness ending, the counting key of a
// pair. A word that is only an ending is kept as it is.
func neutral(w string) string {
	for _, e := range registerEndings {
		if strings.HasSuffix(w, e) && utf8.RuneCountInString(w) > utf8.RuneCountInString(e) {
			return strings.TrimSuffix(w, e)
		}
	}
	return w
}

// Add counts the pairs of one text.
func (c *PhraseCounter) Add(text string) {
	if c.df == nil {
		c.df = map[string]int{}
		c.surface = map[string]string{}
	}
	c.Texts++
	seen := map[string]bool{}
	ws := phraseTokens(text)
	for i := 1; i < len(ws); i++ {
		if ws[i-1] == "" || ws[i] == "" {
			// pairs across a break are not adjacent words
			continue
		}
		p := neutral(ws[i-1]) + " " + neutral(ws[i])
		if !seen[p] {
			seen[p] = true
			c.df[p]++
			if _, ok := c.surface[p]; !ok {
				c.surface[p] = ws[i-1] + " " + ws[i]
			}
		}
	}
	if len(c.df) > phrasePrune {
		// a pair used once in this many texts is not a habit
		for p, n := range c.df {
			if n < 2 {
				delete(c.df, p)
				delete(c.surface, p)
			}
		}
	}
}

// phraseTokens returns the words of a text's prose, lower-cased and without
// punctuation; a word with no letter (a number, a symbol) breaks the run.
func phraseTokens(text string) []string {
	var out []string
	for _, w := range strings.Fields(Prose(text)) {
		w = strings.ToLower(strings.Trim(w, ".,:;!?\"'()[]{}<>“”‘’「」…·-*#|"))
		if !strings.ContainsFunc(w, unicode.IsLetter) || utf8.RuneCountInString(w) > 20 {
			out = append(out, "")
			continue
		}
		out = append(out, w)
		if len(out) == phraseWords {
			break
		}
	}
	return out
}

// Phrases compares the agent's pairs with the user's. It returns nil when
// the user wrote too few long messages to compare with.
func Phrases(agent, user *PhraseCounter) []Phrase {
	if agent == nil || user == nil || agent.Texts == 0 || user.Texts < MinUserMsgs {
		return nil
	}
	var out []Phrase
	for p, n := range agent.df {
		if n < PhraseMinAnswers {
			continue
		}
		u := user.df[p]
		ratio := (float64(n) / float64(agent.Texts)) / ((float64(u) + 0.5) / float64(user.Texts+1))
		if ratio >= PhraseMinRatio {
			out = append(out, Phrase{Text: agent.surface[p], Answers: n, UserMsgs: u, Ratio: ratio})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Answers != out[j].Answers {
			return out[i].Answers > out[j].Answers
		}
		return out[i].Text < out[j].Text
	})
	if len(out) > phraseMax {
		out = out[:phraseMax]
	}
	return out
}

// LongUserText reports a user message long enough to compare as writing.
func LongUserText(text string) bool {
	return utf8.RuneCountInString(strings.TrimSpace(Prose(text))) >= UserMinRunes
}
