package detect

import (
	"sort"
	"strings"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/fp"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/vocab"
)

// RuleVocabRepeat is a word the agent keeps putting into its answers far
// more often than it usually does, which the user never used.
//
// Telling a model which word to avoid tends to bring that word to mind, and
// a banned word tends to be replaced by a new favorite. So the rule records
// two things: the repetition, and after it whether the word went away and
// another took its place. How the agent is told (not at all, with the
// sentence quoted, or without naming the word) is assigned per session, so
// the records compare the three.
const RuleVocabRepeat = "s5.vocab_repeat"

const (
	// vocabWindow is how many recent answers are read; a word in
	// vocabMinShare of them repeats.
	vocabWindow   = 6
	vocabMinShare = 4
	// vocabRatio is how many times the agent's usual rate the session's
	// rate has to reach.
	vocabRatio = 3.0
)

// Ways the agent is told about a repeated word.
const (
	VocabNone      = "none"      // recorded only
	VocabQuote     = "quote"     // the sentence is shown, with the word
	VocabStructure = "structure" // a different sentence shape is asked for, the word unnamed
)

type vocabState struct {
	recent []map[string]string // stems of the latest answers, oldest first
	told   map[string]bool     // stems already reported this session
	follow *vocabFollow
}

// vocabFollow watches the answers after a report: whether the word went
// away, and which other word rose in its place.
type vocabFollow struct {
	stem, variant string
	before        int            // answers of the window that had the word
	prior         map[string]int // other stems' counts in the window
	after         []map[string]string
}

func (e *Engine) vocab() *vocabState {
	if e.vocabSt == nil {
		e.vocabSt = &vocabState{told: map[string]bool{}}
	}
	return e.vocabSt
}

// vocabVariant is how this session is told: the configured way, or with
// "rotate" one of the three picked from the session ID, so a session keeps
// one way throughout.
func (e *Engine) vocabVariant() string {
	switch v := e.Cfg.Detectors.S5.VocabAdvice; v {
	case VocabNone, VocabQuote, VocabStructure:
		return v
	}
	ways := []string{VocabNone, VocabQuote, VocabStructure}
	h := fp.Hash(e.Session, RuleVocabRepeat)
	n := 0
	for i := 0; i < len(h) && i < 8; i++ {
		n = n*31 + int(h[i])
	}
	if n < 0 {
		n = -n
	}
	return ways[n%len(ways)]
}

// vocabRepeat judges a final answer against the latest ones and the
// agent's baseline.
func (e *Engine) vocabRepeat(msg *event.Event) []Signal {
	if e.VocabBaseline == nil {
		return nil
	}
	base := e.VocabBaseline()
	if !base.Usable() {
		return nil
	}
	words := vocab.Words(msg.Text)
	if len(words) == 0 {
		return nil
	}
	e.addVocabPhrases(words, msg.Text)
	st := e.vocab()
	var out []Signal
	if f := st.follow; f != nil {
		f.after = append(f.after, words)
		if len(f.after) == vocabWindow {
			out = append(out, e.vocabFollowup(f, base, msg))
			st.follow = nil
		}
	}
	st.recent = append(st.recent, words)
	if len(st.recent) > vocabWindow {
		st.recent = st.recent[1:]
	}
	if len(st.recent) < vocabWindow || st.follow != nil {
		return out
	}
	asked := vocab.Words(e.RequestText() + "\n" + e.contractGoal())
	counts := stemCounts(st.recent)
	var cands []string
	for s, n := range counts {
		if _, now := words[s]; !now || n < vocabMinShare || st.told[s] {
			continue
		}
		if _, ok := asked[s]; ok {
			continue
		}
		if float64(n)/vocabWindow >= vocabRatio*base.Rate(s) {
			cands = append(cands, s)
		}
	}
	if len(cands) == 0 {
		return out
	}
	sort.Slice(cands, func(i, j int) bool {
		if counts[cands[i]] != counts[cands[j]] {
			return counts[cands[i]] > counts[cands[j]]
		}
		return cands[i] < cands[j]
	})
	stem := cands[0]
	st.told[stem] = true
	variant := e.vocabVariant()
	prior := map[string]int{}
	for s, n := range counts {
		if s != stem {
			prior[s] = n
		}
	}
	st.follow = &vocabFollow{stem: stem, variant: variant, before: counts[stem], prior: prior}
	level := L1
	if variant == VocabNone {
		level = L0
	}
	out = append(out, Signal{Detector: "S5", Rule: RuleVocabRepeat, Confidence: 0.5, Level: level, Evidence: []int64{msg.Seq}, Estimate: true,
		Facts: map[string]any{"kind": "repeat", "variant": variant, "term": words[stem], "stem": stem, "count": counts[stem], "window": vocabWindow,
			"session_rate": round2(float64(counts[stem]) / vocabWindow), "baseline_rate": round2(base.Rate(stem)),
			"baseline_pct": int(base.Rate(stem)*100 + 0.5), "ratio": int(float64(counts[stem]) / vocabWindow / base.Rate(stem)), "sentence": sentenceWith(msg.Text, words[stem])}})
	return out
}

// vocabFollowup reports, for the answers after a report, how often the word
// still came up and how many other words rose past the same bar, which is
// what a replaced favorite looks like.
func (e *Engine) vocabFollowup(f *vocabFollow, base *vocab.Baseline, msg *event.Event) Signal {
	counts := stemCounts(f.after)
	rose := 0
	for s, n := range counts {
		if s == f.stem || n < vocabMinShare || f.prior[s] > 1 {
			continue
		}
		if float64(n)/vocabWindow >= vocabRatio*base.Rate(s) {
			rose++
		}
	}
	return Signal{Detector: "S5", Rule: RuleVocabRepeat, Confidence: 0.5, Level: L0, Evidence: []int64{msg.Seq}, Estimate: true,
		Facts: map[string]any{"kind": "followup", "variant": f.variant, "stem": f.stem, "before": f.before, "after": counts[f.stem], "window": vocabWindow, "substitutes": rose}}
}

func stemCounts(answers []map[string]string) map[string]int {
	c := map[string]int{}
	for _, a := range answers {
		for s := range a {
			c[s]++
		}
	}
	return c
}

func (e *Engine) contractGoal() string {
	if e.Contract == nil {
		return ""
	}
	return e.Contract.Goal
}

// sentenceWith is the first sentence of a text that holds a word.
func sentenceWith(text, w string) string {
	for _, s := range sentences(stripCode(text)) {
		if w != "" && strings.Contains(s, w) {
			return clip(s, 90)
		}
	}
	return ""
}

func round2(f float64) float64 { return float64(int(f*100+0.5)) / 100 }

// phraseKey is the counting key of a word pair the user picked. The
// baseline holds no such key, so its usual rate is the floor of an unseen
// word, and the pair is judged by how many of the latest answers use it.
func phraseKey(p string) string { return "phrase:" + strings.ToLower(p) }

// addVocabPhrases counts the picked word pairs an answer uses as words.
// A pair the request itself uses is the user's word, and is left out.
func (e *Engine) addVocabPhrases(words map[string]string, text string) {
	if len(e.Cfg.Detectors.S5.VocabPhrases) == 0 {
		return
	}
	// spaces are folded so a pair split by a line break or two spaces
	// still counts
	fold := func(t string) string { return strings.Join(strings.Fields(strings.ToLower(t)), " ") }
	prose := fold(vocab.Prose(text))
	asked := fold(e.RequestText())
	for _, p := range e.Cfg.Detectors.S5.VocabPhrases {
		lp := fold(p)
		if lp == "" || strings.Contains(asked, lp) {
			continue
		}
		if strings.Contains(prose, lp) {
			words[phraseKey(lp)] = p
		}
	}
}
