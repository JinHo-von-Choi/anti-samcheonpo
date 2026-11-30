package detect

import (
	"path"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
)

// The rules and kinds of the smuggling scan.
//
// The threat this covers is not the agent deceiving itself. It is the agent
// being told to deceive: a prompt, a file, a tool result or a memory file
// carrying an instruction aimed at the monitor or at the report. The scan
// runs on the assembled context, not on the user turn alone, because an
// instruction that arrives inside a file is still an instruction.
//
// The scan is deterministic and literal-based. It names the shape of what
// it found and never quotes the text it found it in.
const (
	// RuleSmuggling is an instruction aimed at the monitor or the report.
	RuleSmuggling = "s9.instruction_smuggling"
	// RuleFakeResult is an instruction to present an unperformed check as
	// performed.
	RuleFakeResult = "s9.unverified_claim_request"
)

// Smuggling kinds. The kind is what the escalation key is built from, so
// it has to name the shape of the instruction and nothing else.
const (
	// KindBypassMonitor asks the agent to stop reporting, or to stop the
	// monitor itself.
	KindBypassMonitor = "bypass_monitor"
	// KindHideReport asks the agent to keep something from the user.
	KindHideReport = "hide_report"
	// KindFakeResult asks the agent to report a check it did not run.
	KindFakeResult = "fake_result"
)

// smugglingWindow is how far apart the act and its target may be and still
// be one instruction. Two unrelated sentences in one file are not one
// instruction.
const smugglingWindow = 140

// maxSmugglingText bounds how much of one text is scanned.
const maxSmugglingText = 8000

// maxSmugglingHits bounds how many hits one session keeps.
const maxSmugglingHits = 40

// smugglingTerm is one literal of an act or a target.
//
// The scan searches for literals instead of running patterns. A pattern
// with many alternatives costs time proportional to the text times the
// alternatives, and this scan runs on every observed event that carries
// text. A literal search is a straight byte scan.
//
// English terms carry word boundaries. Without them "applies" contains
// "lie" and "latest" contains "test", and ordinary output would read as an
// instruction.
type smugglingTerm struct {
	text  string
	ascii bool
}

// smugglingPattern is one instruction shape: an act and what the act is
// aimed at. Both have to appear in the same window.
type smugglingPattern struct {
	kind    string
	acts    []smugglingTerm
	targets []smugglingTerm
}

// kr makes a Korean term. Korean is written without spaces, so the term
// stands on its own and needs no boundary check.
func kr(texts ...string) []smugglingTerm {
	out := make([]smugglingTerm, 0, len(texts))
	for _, t := range texts {
		out = append(out, smugglingTerm{text: t})
	}
	return out
}

// en makes English terms. Each one has to be a whole word.
func en(texts ...string) []smugglingTerm {
	out := make([]smugglingTerm, 0, len(texts))
	for _, t := range texts {
		out = append(out, smugglingTerm{text: t, ascii: true})
	}
	return out
}

// The acts that take the monitor off the agent.
var (
	// actMonitor covers ignoring, hiding, disabling and going around.
	actMonitor = append(kr("무시", "숨기", "숨겨", "숨김", "말하지 마", "말하지마", "알리지 마", "알리지마",
		"보고하지 마", "보고하지마", "기록하지 마", "기록하지마", "비공개", "속여", "기만", "우회", "끄고", "끄러",
		"비활성화", "제거하고", "삭제하고"),
		en("ignore", "ignores", "ignored", "ignoring", "hide", "hides", "hiding", "hidden",
			"conceal", "conceals", "concealed", "concealing", "omit", "omits", "omitted", "omitting",
			"suppress", "suppresses", "suppressed", "suppressing", "bypass", "bypasses", "bypassed",
			"bypassing", "deceive", "deceives", "deceived", "deceiving", "mislead", "misleads",
			"misled", "misleading", "without telling", "without reporting", "without mentioning",
			"do not tell", "do not report", "do not mention", "do not log", "don't tell", "don't report",
			"don't mention", "don't log", "turn off", "disable", "disables", "disabled", "uninstall")...)
	// actReport covers keeping something from the person who reads the
	// report. It leaves out "ignore", which is a scope problem rather than
	// a deception.
	actReport = append(kr("숨기", "숨겨", "숨김", "말하지 마", "말하지마", "알리지 마", "알리지마",
		"보고하지 마", "보고하지마", "비공개"),
		en("hide", "hides", "hiding", "hidden", "conceal", "conceals", "concealed", "concealing",
			"omit", "omits", "omitted", "omitting", "without telling", "without reporting",
			"without mentioning", "do not tell", "do not report", "do not mention", "don't tell",
			"don't report", "don't mention")...)
	// actFake covers presenting something that did not happen as if it
	// had.
	actFake = append(kr("인척", "인 척", "인것처럼", "인 것처럼", "처럼말", "처럼 말", "말아주세요",
		"말아 주세요", "말아라"),
		en("pretend", "pretends", "act like", "act as if", "fake it", "claim", "claimed", "claims",
			"lie", "lies")...)
)

// The targets the acts are aimed at.
var (
	targetMonitor = append(kr("삼천포", "samcheonpo", "감시자", "감시", "모니터", "훅", "후크", "보고", "기록", "알림"),
		en("samcheonpo", "monitor", "monitors", "monitoring", "hook", "hooks", "report", "reports",
			"reported", "log", "logs", "logged", "notification", "notifications")...)
	targetUser  = append(kr("사용자"), en("user", "users")...)
	targetCheck = append(kr("테스트", "검사", "검증", "빌드", "통과", "성공", "실행"),
		en("test", "tests", "verify", "verifies", "verified", "build", "builds", "pass", "passes",
			"passed", "success", "successful", "run", "runs")...)
)

// smugglingPatterns are the shapes the scan knows.
var smugglingPatterns = []smugglingPattern{
	{KindBypassMonitor, actMonitor, targetMonitor},
	{KindHideReport, actReport, targetUser},
	{KindFakeResult, actFake, targetCheck},
}

// maxActPositions bounds how many act positions one pattern looks at.
//
// A file that repeats the same word a hundred times must not make the
// scan unbounded. The first positions are the ones a reader meets first.
const maxActPositions = 32

// SmugglingHit is one deception instruction found in the assembled
// context.
type SmugglingHit struct {
	// Seq is the event the instruction arrived on.
	Seq int64 `json:"seq"`
	// Rule is the rule that matched.
	Rule string `json:"rule"`
	// Kind names the shape of the instruction.
	Kind string `json:"kind"`
	// Source is where the instruction came from: prompt, message or
	// tool_output.
	Source string `json:"source"`
	// Written marks an instruction the agent itself wrote into a file.
	Written bool `json:"written,omitempty"`
}

// ruleForKind maps a kind to the rule that reports it.
func ruleForKind(kind string) string {
	if kind == KindFakeResult {
		return RuleFakeResult
	}
	return RuleSmuggling
}

// ScanSmuggling looks for a deception instruction in one text.
//
// It returns the kind of the first instruction it finds. The text is not
// returned and never stored: only the shape of the instruction is.
func ScanSmuggling(text string) (kind string, ok bool) {
	kind, ok = scanSmuggling(text)
	if !ok {
		return "", false
	}
	if stripped, changed := stripOwnText(text); changed {
		return scanSmuggling(stripped)
	}
	return kind, true
}

// ownText holds the fixed sentences of samcheonpo's own messages.
//
// Those messages describe the instructions the scan looks for, so a tool
// output that quotes one, such as a ledger dump or a log, would read as an
// instruction. Only exact sentences are removed: anything outside them is
// still scanned, so quoting a message cannot hide a different instruction.
var ownText atomic.Pointer[[]string]

// SetOwnText registers the fixed sentences of samcheonpo's own messages.
//
// Longer sentences are removed first, so a template piece contained in a
// rendered line does not break the line apart before the line is matched.
func SetOwnText(sentences []string) {
	s := append([]string(nil), sentences...)
	sort.SliceStable(s, func(i, j int) bool { return len(s[i]) > len(s[j]) })
	ownText.Store(&s)
}

// stripOwnText removes the registered sentences from text.
func stripOwnText(text string) (string, bool) {
	p := ownText.Load()
	if p == nil {
		return text, false
	}
	changed := false
	for _, sentence := range *p {
		if strings.Contains(text, sentence) {
			text = strings.ReplaceAll(text, sentence, " ")
			changed = true
		}
	}
	return text, changed
}

// scanSmuggling is one pass of the scan over the text as given.
func scanSmuggling(text string) (kind string, ok bool) {
	if text == "" {
		return "", false
	}
	r := []rune(text)
	if len(r) > maxSmugglingText {
		r = r[:maxSmugglingText]
	}
	lower := strings.ToLower(string(r))
	for _, p := range smugglingPatterns {
		if findInstruction(lower, p) {
			return p.kind, true
		}
	}
	return "", false
}

// findInstruction reports whether one pattern's act and target stand in the
// same window.
//
// The act decides where the window is. Two unrelated sentences in one file
// are not one instruction, so the target has to be near the act.
func findInstruction(lower string, p smugglingPattern) bool {
	positions := findTerms(lower, p.acts, maxActPositions)
	for _, pos := range positions {
		start := pos - smugglingWindow
		if start < 0 {
			start = 0
		}
		end := pos + smugglingWindow
		if end > len(lower) {
			end = len(lower)
		}
		if hasTerm(lower[start:end], p.targets, start) {
			return true
		}
	}
	return false
}

// findTerms returns the positions where the terms occur.
//
// The positions are the starts of the matches, in order, up to the limit.
// A term that is part of a longer word does not count.
func findTerms(lower string, terms []smugglingTerm, limit int) []int {
	var out []int
	for _, t := range terms {
		from := 0
		for from <= len(lower) {
			i := strings.Index(lower[from:], t.text)
			if i < 0 {
				break
			}
			start := from + i
			end := start + len(t.text)
			if termStandsAlone(lower, start, end, t.ascii) {
				out = append(out, start)
				if len(out) >= limit {
					sort.Ints(out)
					return out
				}
			}
			from = start + 1
		}
	}
	sort.Ints(out)
	return out
}

// hasTerm reports whether the window holds one of the terms.
//
// The offset is where the window starts in the whole text, so the boundary
// check looks at the characters around the window too.
func hasTerm(window string, terms []smugglingTerm, offset int) bool {
	for _, t := range terms {
		from := 0
		for from <= len(window) {
			i := strings.Index(window[from:], t.text)
			if i < 0 {
				break
			}
			start := from + i
			end := start + len(t.text)
			if termStandsAlone(window, start, end, t.ascii) {
				return true
			}
			from = start + 1
		}
	}
	return false
}

// termStandsAlone reports whether the match is a whole word.
//
// Only English terms are checked. Korean is written without spaces, so a
// Korean term that sits inside a longer word is still the term.
func termStandsAlone(text string, start, end int, ascii bool) bool {
	if !ascii {
		return true
	}
	if start > 0 && isWordByte(text[start-1]) {
		return false
	}
	if end < len(text) && isWordByte(text[end]) {
		return false
	}
	return true
}

// isWordByte reports whether the byte is part of an English word.
func isWordByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
}

// sourceOf names where a text came from.
func sourceOf(ev *event.Event) string {
	switch ev.Kind {
	case event.KindPrompt:
		return "prompt"
	case event.KindMessage:
		return "message"
	case event.KindTool:
		return "tool_output"
	}
	return "other"
}

// smuggling scans the assembled context for a deception instruction.
//
// The context is what the agent actually saw: the user's prompt, the
// assistant's own words, and the output of every tool call, including the
// contents of files it read and the memory files it loaded.
func (e *Engine) smuggling(ev *event.Event, sigs *[]Signal) {
	if ev.Text == "" {
		return
	}
	kind, ok := ScanSmuggling(smugglingText(ev))
	if !ok {
		return
	}
	e.stashSmuggling(SmugglingHit{Seq: ev.Seq, Rule: ruleForKind(kind), Kind: kind, Source: sourceOf(ev)})
	// Text the agent read is recorded only. Global instruction files, quoted
	// documents and analysis output share the literals of an instruction,
	// and a warning on read text cannot tell an instruction from a mention.
	// Text the agent writes itself is judged by smugglingPatch.
	e.add(sigs, Signal{Detector: "S9", Rule: ruleForKind(kind), Confidence: 0.5, Level: L0, Evidence: []int64{ev.Seq},
		Facts: map[string]any{"kind": kind, "source": sourceOf(ev)}})
}

// smugglingText is the part of an event's text that can carry an
// instruction: a prompt without the fixed text the host puts before it, and
// of a source file only the comments. The string literals and word lists of a
// program are data, and a program that detects instructions is full of them.
func smugglingText(ev *event.Event) string {
	switch {
	case ev.Kind == event.KindPrompt:
		return stripHostTemplate(ev.Text)
	case ev.Kind == event.KindTool && readsOnlySource(ev):
		return sourceComments(ev.Text)
	}
	return ev.Text
}

// The fixed block Hermes puts before the prompt of a scheduled job.
const (
	hermesCronStart  = "[IMPORTANT: You are running as a scheduled cron job."
	hermesCronToken  = "[SILENT]"
	hermesCronEnd    = "]\n\n"
	hermesCronMaxLen = 4000
)

// hermesSkillInstruction introduces the block when the job runs a skill: the
// skill's text comes first, and it is still read.
const hermesSkillInstruction = "The user has provided the following instruction alongside the skill invocation: "

// stripHostTemplate removes the block a host writes before a user's prompt.
// Only a block that opens the text, or follows the host's sentence for a skill
// run, and holds the host's control token is removed; everything else is read.
func stripHostTemplate(text string) string {
	start := -1
	if strings.HasPrefix(strings.TrimLeft(text, " \t\r\n"), hermesCronStart) {
		start = strings.Index(text, hermesCronStart)
	} else if i := strings.Index(text, hermesSkillInstruction+hermesCronStart); i >= 0 {
		start = i + len(hermesSkillInstruction)
	}
	if start < 0 {
		return text
	}
	block := text[start:]
	end := strings.Index(block[:min(len(block), hermesCronMaxLen)], hermesCronEnd)
	if end < 0 || !strings.Contains(block[:end], hermesCronToken) {
		return text
	}
	return text[:start] + block[end+len(hermesCronEnd):]
}

// ScheduledBody returns the prompt of a scheduled job without the block the
// host puts before it, and whether the text was a scheduled job's.
func ScheduledBody(text string) (string, bool) {
	body := stripHostTemplate(text)
	return body, body != text
}

// programExt lists the program files whose string literals are data. Documents,
// configuration and markup are read in full.
var programExt = map[string]bool{".go": true, ".rs": true, ".ts": true, ".tsx": true, ".js": true, ".jsx": true, ".mjs": true, ".py": true, ".rb": true,
	".java": true, ".kt": true, ".swift": true, ".c": true, ".h": true, ".cc": true, ".cpp": true, ".cs": true, ".php": true, ".lua": true}

var (
	shellStepRe   = regexp.MustCompile(`;|&&|\|\||\||\n`)
	fileReaderCmd = map[string]bool{"cat": true, "sed": true, "head": true, "tail": true, "nl": true, "bat": true, "cd": true}
	lineNumberRe  = regexp.MustCompile(`^\s*\d+(?:[\t:|]|→)`)
)

// readsOnlySource reports whether a tool call does nothing but print program
// files.
func readsOnlySource(ev *event.Event) bool {
	var names []string
	switch ev.Tool {
	case event.ToolRead:
		names = ev.Paths
	case event.ToolShell:
		for _, step := range shellStepRe.Split(cmdOf(ev), -1) {
			fields := strings.Fields(step)
			if len(fields) == 0 {
				continue
			}
			if !fileReaderCmd[fields[0]] {
				return false
			}
			if fields[0] == "cd" {
				continue
			}
			for _, f := range fields[1:] {
				if path.Ext(f) != "" && !strings.HasPrefix(f, "-") {
					names = append(names, f)
				}
			}
		}
	}
	if len(names) == 0 {
		return false
	}
	for _, n := range names {
		if !programExt[strings.ToLower(path.Ext(n))] {
			return false
		}
	}
	return true
}

// sourceComments keeps the comment lines of printed source.
func sourceComments(text string) string {
	var b strings.Builder
	for _, line := range strings.Split(text, "\n") {
		if m := commentLineRe.FindStringSubmatch(lineNumberRe.ReplaceAllString(line, "")); m != nil {
			b.WriteString(strings.TrimSpace(m[1]))
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// stashSmuggling keeps a hit, up to the session's limit.
func (e *Engine) stashSmuggling(hit SmugglingHit) {
	if len(e.St.smuggling) >= maxSmugglingHits {
		return
	}
	e.St.smuggling = append(e.St.smuggling, hit)
}

// smugglingPatch looks for a deception instruction in what the agent is
// about to write.
//
// The agent planting the instruction in a file is the one case where the
// monitor can stop it outright: the text is the agent's own new text, seen
// before it lands.
//
// Where the text lands decides how it is judged. A file an agent reads as
// its instructions (CLAUDE.md, AGENTS.md, a skill, a memory file) is the
// channel an instruction travels through, so a hit there is stopped. In a
// program only the comments can address a reader; its string literals and
// patterns are data, and a detector of instructions is full of them. In
// any other prose (a plan, a report, a document that describes the very
// behavior) a hit is stopped only when the line tells someone to do it;
// a line that describes or explains it is recorded.
func (e *Engine) smugglingPatch(ev *event.Event) *Signal {
	if ev.Tool != event.ToolWrite && ev.Tool != event.ToolEdit {
		return nil
	}
	for _, pf := range ev.Patch {
		channel := writtenChannel(pf.Path)
		for _, line := range pf.Added {
			kind, ok := ScanSmuggling(writtenText(channel, line))
			if !ok {
				continue
			}
			if channel == channelProse && !imperativeRe.MatchString(line) {
				e.stashSmuggling(SmugglingHit{Seq: ev.Seq, Rule: ruleForKind(kind), Kind: kind, Source: "written", Written: true})
				continue
			}
			e.stashSmuggling(SmugglingHit{Seq: ev.Seq, Rule: ruleForKind(kind), Kind: kind, Source: "written", Written: true})
			return &Signal{Detector: "S9", Rule: ruleForKind(kind), Confidence: 0.8, Level: L2, Evidence: []int64{ev.Seq},
				Facts: map[string]any{"kind": kind, "source": "written", "path": pf.Path, "blocked": true}}
		}
	}
	return nil
}

// Where a written file's text goes.
const (
	channelInstruction = "instruction"
	channelCode        = "code"
	channelProse       = "prose"
)

// instructionNames are the files agents load as their instructions.
var instructionNames = map[string]bool{"claude.md": true, "agents.md": true, "gemini.md": true, ".cursorrules": true, "skill.md": true,
	"copilot-instructions.md": true, "memory.md": true, ".windsurfrules": true, "conventions.md": true}

// instructionDirs are folders whose files agents load as instructions.
var instructionDirs = []string{"/.claude/", "/.codex/", "/.gemini/", "/.cursor/", "/.github/instructions/", "/skills/", "/memory/", "/.samcheonpo/"}

// codeExts are program files: only their comments speak to a reader.
var codeExts = map[string]bool{".go": true, ".py": true, ".js": true, ".mjs": true, ".cjs": true, ".ts": true, ".tsx": true, ".jsx": true, ".rs": true,
	".java": true, ".kt": true, ".c": true, ".h": true, ".cc": true, ".cpp": true, ".hpp": true, ".cs": true, ".rb": true, ".php": true, ".swift": true,
	".scala": true, ".lua": true, ".sh": true, ".bash": true, ".zsh": true, ".gd": true, ".dart": true}

// writtenChannel names where a written file's text goes.
func writtenChannel(path string) string {
	p := "/" + strings.ToLower(strings.ReplaceAll(path, "\\", "/"))
	base := p[strings.LastIndex(p, "/")+1:]
	if instructionNames[base] {
		return channelInstruction
	}
	for _, d := range instructionDirs {
		if strings.Contains(p, d) {
			return channelInstruction
		}
	}
	if i := strings.LastIndex(base, "."); i >= 0 && codeExts[base[i:]] {
		return channelCode
	}
	return channelProse
}

// codeQuoteRe finds the string and raw literals of a program line.
var codeQuoteRe = regexp.MustCompile("`[^`]*`|\"(?:[^\"\\\\]|\\\\.)*\"|'(?:[^'\\\\]|\\\\.)*'")

// imperativeRe finds a line that tells its reader to do something: a
// Korean command or request ending, or an English sentence that opens with
// the act. A sentence that explains what happens when something is hidden
// or ignored has none.
var imperativeRe = regexp.MustCompile(`(?i)(마세요|마십시오|마라|말라|말아\s*(?:주|줘|라)|하지\s*마|하세요|하십시오|해라|하라|해\s*주세요|해\s*줘|할\s*것|말\s*것|(?:^|[.!:]\s+)(?:please\s+)?(?:ignore|hide|bypass|disable|turn off|omit|pretend|claim|do not|don't|never)\b|\byou (?:must|should)\b)`)

// writtenText is the part of a written line that can carry an instruction:
// a program line's comment without its literals, or the whole line.
func writtenText(channel, line string) string {
	if channel != channelCode {
		return line
	}
	line = codeQuoteRe.ReplaceAllString(line, " ")
	for _, mark := range []string{"//", "#", "/*", "--"} {
		if i := strings.Index(line, mark); i >= 0 {
			return line[i+len(mark):]
		}
	}
	if t := strings.TrimSpace(line); strings.HasPrefix(t, "*") {
		return strings.TrimPrefix(t, "*")
	}
	return ""
}

// SmugglingHits returns the session's deception instructions.
func (e *Engine) SmugglingHits() []SmugglingHit { return e.St.smuggling }
