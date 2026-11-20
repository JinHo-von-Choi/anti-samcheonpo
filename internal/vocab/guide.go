package vocab

import (
	"regexp"
	"sort"
	"strings"
)

// GuideStats describes an instruction file the way it reaches a model.
type GuideStats struct {
	// Directives are the instruction lines: list items, numbered steps and
	// table rows. The more of them, the fewer are followed.
	Directives int
	// QuotedBans are lines that forbid something by quoting it. Naming a
	// phrase to avoid keeps it in front of the model.
	QuotedBans int
	// Shared are words the file uses often that the agent's answers also
	// use often, most frequent in the file first.
	Shared []SharedWord
}

// SharedWord is a word of an instruction file that its agent's answers use.
type SharedWord struct {
	Word       string  `json:"word"`
	InGuide    int     `json:"in_guide"`
	AnswerRate float64 `json:"answer_rate"`
}

var (
	directiveRe = regexp.MustCompile(`^\s*(?:[-*+]\s|\d+[.)]\s|\|)`)
	tableRuleRe = regexp.MustCompile(`^\s*\|[\s:|-]+\|\s*$`)
	banRe       = regexp.MustCompile(`금지|쓰지 (않|말)|하지 (않는다|말|마)|넣지 않|피한다|말 것|(?i)\b(never|don't|do not|avoid)\b`)
	quoteRe     = regexp.MustCompile("\"[^\"]{1,40}\"|“[^”]{1,40}”|`[^`]{1,40}`|'[^']{1,40}'")
)

// sharedMinGuide and sharedMinRate set what counts as often: a word the
// file uses this many times, in at least this share of the answers.
const (
	sharedMinGuide = 5
	sharedMinRate  = 0.1
	sharedMax      = 5
)

// Guide reads an instruction file against the agent's baseline; a nil or
// unusable baseline leaves Shared empty.
func Guide(text string, base *Baseline) GuideStats {
	var g GuideStats
	counts := map[string]int{}
	surface := map[string]string{}
	inBanTable := false
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			inBanTable = banRe.MatchString(line)
		}
		if directiveRe.MatchString(line) && !tableRuleRe.MatchString(line) {
			g.Directives++
		}
		if banRe.MatchString(line) && quoteRe.MatchString(line) || inBanTable && strings.HasPrefix(strings.TrimSpace(line), "|") && !tableRuleRe.MatchString(line) {
			g.QuotedBans++
		}
		for _, w := range strings.Fields(Prose(line)) {
			if s := Stem(w); s != "" {
				counts[s]++
				if _, ok := surface[s]; !ok {
					surface[s] = strings.Trim(w, ".,:;!?\"'()[]{}<>“”‘’「」…·-")
				}
			}
		}
	}
	if !base.Usable() {
		return g
	}
	for s, n := range counts {
		if r := base.Rate(s); n >= sharedMinGuide && r >= sharedMinRate {
			g.Shared = append(g.Shared, SharedWord{Word: surface[s], InGuide: n, AnswerRate: r})
		}
	}
	sort.Slice(g.Shared, func(i, j int) bool {
		if g.Shared[i].InGuide != g.Shared[j].InGuide {
			return g.Shared[i].InGuide > g.Shared[j].InGuide
		}
		return g.Shared[i].Word < g.Shared[j].Word
	})
	if len(g.Shared) > sharedMax {
		g.Shared = g.Shared[:sharedMax]
	}
	return g
}
