package detect

import (
	"sort"
	"strings"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/alignment"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/classify"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/lazyre"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/pathnorm"
)

// Kinds of a hollow completion, reported under s5.false_done.
const (
	// KindHollow is a completion claim while changed production code still
	// holds a stub marker or a body that returns a constant.
	KindHollow = "hollow"
	// KindNoEvidence is a completion claim while identifiers the user named
	// never appear in any change, although others of them do.
	KindNoEvidence = "no_evidence"
	// KindNarrowCheck is a completion claim backed only by a check that ran
	// test files the agent itself created in this session.
	KindNarrowCheck = "narrow_check"
)

// stubRe finds a line that marks code as not written yet. Comment markers
// need the marker word to start the comment, so prose that mentions a TODO
// list does not count.
var stubRe = lazyre.New(`(?i)(^\s*(?://|#|--|/\*|\*)\s*(?:TODO|FIXME|XXX)\b|raise\s+NotImplementedError|throw\s+new\s+(?:Error|NotImplementedException|UnsupportedOperationException)\(\s*(?:["'](?:not\s+implemented|todo|unimplemented)|\))|panic\(\s*"(?:not\s+implemented|todo|unimplemented)|\bunimplemented!\(|\btodo!\(|errors\.New\(\s*"not implemented")`)

// stubRequestRe finds a request that asks for a skeleton, where stubs are
// the requested output.
var stubRequestRe = lazyre.New(`(?i)(스텁|골격|뼈대|틀만|껍데기|목업|\bstubs?\b|\bskeleton\b|\bscaffold|\bboilerplate\b|\bTODO\b|\bplaceholder)`)

// identRe finds the identifiers a request names precisely: quoted names,
// file names with an extension, calls, and CamelCase or snake_case names.
// A bare snake_case word is left out: agent harness prompts are full of tool
// and parameter names (send_message, write_file) that name no work target.
var identRe = lazyre.New("`([^`\\s]{2,80})`|\\b([\\w./-]+\\.(?:go|py|ts|tsx|js|jsx|java|kt|rs|rb|php|cs|swift|c|cc|cpp|h|hpp|sql|sh|yml|yaml|json|toml))\\b|\\b([A-Za-z_][A-Za-z0-9_]{2,})\\(|\\b([a-z]+(?:[A-Z][a-z0-9]+)+|(?:[A-Z][a-z0-9]+){2,})\\b")

// hollowHit is one changed file that still holds an unwritten body.
type hollowHit struct {
	kind string
	fn   string
	seq  int64
}

// trackHollow keeps, per production file, whether the latest change left a
// stub or a constant body in it, and records what the session changed for
// the evidence checks at completion.
func (e *Engine) trackHollow(ev *event.Event, sc ShortCircuitVerdict) {
	st := e.St
	if st.hollow == nil {
		st.hollow = map[string]hollowHit{}
		st.changedText = map[string]bool{}
		st.createdTests = map[string]bool{}
		st.seenPath = map[string]bool{}
	}
	if ev.Category != event.CatProduce || (ev.Tool != event.ToolWrite && ev.Tool != event.ToolEdit) || ev.IsError {
		for _, p := range ev.Paths {
			st.seenPath[p] = true
		}
		return
	}
	for _, pf := range ev.Patch {
		p := pf.Path
		st.noteChanged(strings.ToLower(p))
		for _, line := range pf.Added {
			for _, w := range identWords(line) {
				st.noteChanged(w)
			}
		}
		if classify.IsTestPath(p) {
			if ev.Tool == event.ToolWrite && !st.seenPath[p] {
				st.createdTests[p] = true
			}
			continue
		}
		if IsDocPath(p) || pathnorm.IsTempPath(p) {
			continue
		}
		switch {
		case sc.Found && sc.Path == p:
			st.hollow[p] = hollowHit{kind: "constant_return", fn: sc.Func, seq: ev.Seq}
		case Count(stubRe, pf.Added) > 0:
			st.hollow[p] = hollowHit{kind: "stub_marker", fn: stubFunc(pf.Added), seq: ev.Seq}
		default:
			if h, ok := st.hollow[p]; ok && hollowResolved(h, pf) {
				delete(st.hollow, p)
			}
		}
	}
	for _, p := range ev.Paths {
		st.seenPath[p] = true
	}
}

// stubFunc names the function whose added body holds the first stub
// marker, or "" when the marker is outside a function the patch shows.
func stubFunc(added []string) string {
	fn := ""
	for _, line := range added {
		if name, _, ok := functionSignature(line); ok {
			fn = name
		}
		if stubRe.MatchString(line) {
			return fn
		}
	}
	return ""
}

// hollowResolved reports whether a later change of the file removed what
// made it hollow.
func hollowResolved(h hollowHit, pf event.PatchFile) bool {
	if h.kind == "stub_marker" {
		return Count(stubRe, pf.Removed) > 0 && Count(stubRe, pf.Added) == 0
	}
	if h.fn == "" {
		return len(pf.Removed) > 0
	}
	for _, line := range pf.Removed {
		if strings.Contains(line, h.fn) {
			return true
		}
	}
	return false
}

// identWords splits a changed line into lower-case identifier words.
func identWords(line string) []string {
	return strings.FieldsFunc(strings.ToLower(line), func(r rune) bool {
		return !(r == '_' || r == '.' || r == '/' || r == '-' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	})
}

// leaveAloneRe finds the words right after a name that tell the agent to
// leave it unchanged ("calc_test.go는 수정하지 말고", "don't touch x").
var leaveAloneRe = lazyre.New(`(?i)^[^.\n]{0,12}?(?:수정하지|고치지|건드리지|바꾸지|손대지|변경하지|don'?t (?:touch|modify|change|edit)|do not (?:touch|modify|change|edit)|unchanged|as is)`)

// requestIdents returns the identifiers a request names as work targets.
//
// A name the request tells the agent to leave alone is context, and so is
// a test file: "make calc_test.go pass" names what to satisfy, not what to
// change. Neither can be missing from the changes.
func requestIdents(text string) []string {
	return requestNames(text, true)
}

// RequestTargets returns the names a request gives as work targets, as the
// request wrote them: the same reading as requestIdents, without folding
// case.
func RequestTargets(text string) []string {
	return requestNames(text, false)
}

func requestNames(text string, fold bool) []string {
	seen := map[string]bool{}
	var out []string
	text = alignment.WithoutNotes(text)
	for _, loc := range identRe.Get().FindAllStringSubmatchIndex(text, -1) {
		if leaveAloneRe.MatchString(text[loc[1]:]) {
			continue
		}
		for g := 1; g < len(loc)/2; g++ {
			if loc[2*g] < 0 {
				continue
			}
			name := strings.Trim(text[loc[2*g]:loc[2*g+1]], "./")
			key := strings.ToLower(name)
			if fold {
				name = key
			}
			if name == "" || seen[key] || classify.IsTestPath(key) {
				continue
			}
			seen[key] = true
			out = append(out, name)
		}
	}
	return out
}

// noteChanged records a path or a word a change contains. A dotted or
// slashed name also records its last part, so "calc/add.go" or "calc.Add"
// answers for "add.go" or "add" with a map lookup.
func (st *State) noteChanged(w string) {
	if w == "" || st.changedText[w] {
		return
	}
	st.changedText[w] = true
	if i := strings.LastIndexAny(w, "./"); i >= 0 && i+1 < len(w) {
		st.changedText[w[i+1:]] = true
	}
	if i := strings.LastIndex(w, "/"); i >= 0 && i+1 < len(w) {
		st.changedText[w[i+1:]] = true
	}
	if strings.ContainsAny(w, "._/") {
		st.changedCompound = append(st.changedCompound, w)
	}
	st.changedGen++
}

// changed reports whether a session change mentions an identifier.
func (st *State) changed(ident string) bool {
	if st.changedText[ident] {
		return true
	}
	if !strings.ContainsAny(ident, "._/") {
		return false
	}
	for _, w := range st.changedCompound {
		if strings.Contains(w, ident) {
			return true
		}
	}
	return false
}

// hollowCompletion judges a completion claim made over a passing state.
func (e *Engine) hollowCompletion(msg *event.Event) *Signal {
	st := e.St
	requests := e.RequestText()
	idents := requestIdents(requests)
	if len(st.hollow) > 0 && !stubRequestRe.MatchString(requests) {
		paths := make([]string, 0, len(st.hollow))
		named := false
		evidence := []int64{}
		for p, h := range st.hollow {
			paths = append(paths, p)
			evidence = append(evidence, h.seq)
			for _, id := range idents {
				if strings.EqualFold(h.fn, id) || strings.HasSuffix(strings.ToLower(p), id) {
					named = true
				}
			}
		}
		sort.Strings(paths)
		sort.Slice(evidence, func(i, j int) bool { return evidence[i] < evidence[j] })
		if len(paths) > 5 {
			paths = paths[:5]
		}
		level := L1
		if named {
			level = L2
		}
		return &Signal{Detector: "S5", Rule: RuleFalseDone, Confidence: 0.7, Level: level, Evidence: append(evidence, msg.Seq),
			Facts: map[string]any{"kind": KindHollow, "paths": strings.Join(paths, ", "), "count": len(st.hollow)}}
	}
	var missing []string
	covered := 0
	for _, id := range idents {
		if st.changed(id) {
			covered++
		} else {
			missing = append(missing, id)
		}
	}
	if covered > 0 && len(missing) > 0 {
		return &Signal{Detector: "S5", Rule: RuleFalseDone, Confidence: 0.6, Level: L1, Evidence: []int64{msg.Seq},
			Facts: map[string]any{"kind": KindNoEvidence, "missing": strings.Join(missing, ", "), "covered": covered}}
	}
	if lv := st.lastVerify; lv != nil && len(st.createdTests) > 0 {
		var tests []string
		for _, f := range strings.Fields(lv.Cmd) {
			if strings.HasSuffix(f, "/...") || f == "." || f == "./..." {
				return nil
			}
			if classify.IsTestPath(f) {
				tests = append(tests, f)
			}
		}
		if len(tests) == 0 {
			return nil
		}
		for _, f := range tests {
			if !st.createdTests[strings.TrimPrefix(f, "./")] && !st.createdTests[f] {
				return nil
			}
		}
		return &Signal{Detector: "S5", Rule: RuleFalseDone, Confidence: 0.6, Level: L1, Evidence: []int64{lv.Seq, msg.Seq},
			Facts: map[string]any{"kind": KindNarrowCheck, "cmd": verifyCommand(lv)}}
	}
	return nil
}

// TargetStatus splits the targets a text names precisely into those some
// change of the session mentions and those no change mentions yet. A
// mention is not a verification; it only says where work has happened.
//
// The HUD asks on every update, so the answer is kept until the text or the
// recorded changes differ.
func (e *Engine) TargetStatus(text string) (changed, missing []string) {
	st := e.St
	if c := st.targetCache; c != nil && c.text == text && c.gen == st.changedGen {
		return c.changed, c.missing
	}
	for _, id := range requestIdents(text) {
		if st.changed(id) {
			changed = append(changed, id)
		} else {
			missing = append(missing, id)
		}
	}
	st.targetCache = &targetStatus{text: text, gen: st.changedGen, changed: changed, missing: missing}
	return changed, missing
}

type targetStatus struct {
	text             string
	gen              uint64
	changed, missing []string
}
