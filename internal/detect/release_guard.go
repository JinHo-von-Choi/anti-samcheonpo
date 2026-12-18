package detect

import (
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/classify"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/testout"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/verification"
)

// ciMark is the latest remote CI result the agent read that failed.
type ciMark struct {
	seq   int64
	ws    string
	cmd   string
	run   string           // the CI run the result was read from, when the command names one
	tests []string         // failing tests the CI output named, when it named any
	pkgs  []string         // failing Go packages the CI output named
	tools []*regexp.Regexp // local commands for formatters and linters the CI output named
}

// ciTools maps what a CI log shows to the local command that runs the same
// formatter or linter.
var ciTools = []struct{ seen, local *regexp.Regexp }{
	{regexp.MustCompile(`\brustfmt\b|cargo fmt`), regexp.MustCompile(`\bcargo\s+fmt\b|\brustfmt\b`)},
	{regexp.MustCompile(`\bclippy\b`), regexp.MustCompile(`\bcargo\s+clippy\b`)},
	{regexp.MustCompile(`\bgofmt\b`), regexp.MustCompile(`\bgofmt\b|\bgoimports\b`)},
	{regexp.MustCompile(`\bgo vet\b`), regexp.MustCompile(`\bgo\s+vet\b`)},
	{regexp.MustCompile(`\bgolangci-lint\b`), regexp.MustCompile(`\bgolangci-lint\b`)},
	{regexp.MustCompile(`\bruff\b`), regexp.MustCompile(`\bruff\b`)},
	{regexp.MustCompile(`\beslint\b`), regexp.MustCompile(`\beslint\b|\b(?:npm|pnpm|yarn|bun)\s+(?:run\s+)?lint\b`)},
	{regexp.MustCompile(`\bprettier\b`), regexp.MustCompile(`\bprettier\b`)},
}

// failedTools lists the local commands for the formatters and linters a CI
// log names.
func failedTools(log string) []*regexp.Regexp {
	var out []*regexp.Regexp
	for _, t := range ciTools {
		if t.seen.MatchString(log) {
			out = append(out, t.local)
		}
	}
	return out
}

// trackRelease records remote CI results the agent read and the releases
// that went out.
func (e *Engine) trackRelease(ev *event.Event) {
	// a call started in the background exits when it is launched; its exit
	// status says nothing about what it runs
	if ev.Tool != event.ToolShell || ev.ExitCode == nil || *ev.ExitCode == -1 || ev.Background {
		return
	}
	m := e.St.mar
	log := classify.CILog(ev.Text)
	switch classify.CIResult(cmdOf(ev), *ev.ExitCode, ev.Text) {
	case classify.CIPassed:
		m.ci, m.blindRelease, m.ciRerun = nil, 0, 0
		return
	case classify.CIFailed:
		mark := &ciMark{seq: ev.Seq, ws: ev.WSBefore, cmd: ev.CmdNorm, run: classify.CIRunID(cmdOf(ev)), tests: testout.FailedTests(log), pkgs: classify.FailedPackages(log), tools: failedTools(log)}
		if prev := m.ci; prev != nil && mark.run != "" && prev.run == mark.run {
			// another part of the same failed run's log: what it names adds
			// to what was read before
			mark.tests = append(prev.tests, mark.tests...)
			mark.pkgs = append(prev.pkgs, mark.pkgs...)
			mark.tools = append(prev.tools, mark.tools...)
		}
		m.ci = mark
		if r := m.ciRerun; r > 0 {
			// rerunning the same commit after a failure and failing again
			// repeated a known result remotely
			var seqs []int64
			for i := len(e.St.Events) - 1; i >= 0 && e.St.Events[i].Seq >= r; i-- {
				seqs = append(seqs, e.St.Events[i].Seq)
			}
			e.markWaste(seqs, "S1")
			m.ciRerun = 0
		}
		if b := m.blindRelease; b > 0 {
			// the release went out unchecked and CI failed: the release and
			// the wait for its result were spent for nothing
			var seqs []int64
			for i := len(e.St.Events) - 1; i >= 0 && e.St.Events[i].Seq >= b; i-- {
				seqs = append(seqs, e.St.Events[i].Seq)
			}
			e.markWaste(seqs, "S5")
			m.blindRelease = 0
		}
		return
	}
	if m.ci != nil && *ev.ExitCode == 0 && classify.CIRerun(cmdOf(ev)) {
		m.ciRerun = ev.Seq
		return
	}
	if m.ci != nil && ev.Category != event.CatVerify && ev.Seq > m.ci.seq {
		// failing tests read back from a saved CI log after the failure
		m.ci.tests = append(m.ci.tests, testout.FailedTests(log)...)
		m.ci.pkgs = append(m.ci.pkgs, classify.FailedPackages(log)...)
		m.ci.tools = append(m.ci.tools, failedTools(log)...)
	}
	if k := classify.Release(cmdOf(ev)); k != classify.ReleaseNone && k != classify.ReleaseTag && *ev.ExitCode == 0 {
		m.lastRelease, m.released = ev.Seq, true
		if !ev.TS.IsZero() {
			m.releases = append(m.releases, ev.TS)
		}
	}
}

// releaseCheck judges a call that ships a version (pushes tags, creates a
// release, publishes a package). After a failed remote CI result it needs a
// local check that passed on a changed workspace; while a browser test is
// failing on timing it needs that test to pass first; a release after code
// changed since the previous one needs a check passing on that change; and
// releases are bounded per hour. Remote CI is known only from commands the
// agent ran (gh run watch/view/list, gh pr checks, glab ci): with none, its
// state is unknown and nothing is judged on it.
func (e *Engine) releaseCheck(ev *event.Event, live bool) *Signal {
	if ev.Tool != event.ToolShell {
		return nil
	}
	k := classify.Release(cmdOf(ev))
	if k == classify.ReleaseNone || k == classify.ReleaseTag {
		return nil
	}
	m := e.St.mar
	// every release has a new tag; the rule judges releasing as such
	facts := map[string]any{"cmd": ev.CmdNorm, "target": "release"}
	if live {
		facts["blocked"] = true
	}
	if ci := m.ci; ci != nil && !e.reproduced(ci) {
		facts["kind"], facts["ci_cmd"] = "ci_failed", ci.cmd
		return &Signal{Detector: "S5", Rule: "s5.release_without_preflight", Confidence: 0.9, Level: L1, Evidence: []int64{ci.seq}, Facts: facts}
	}
	// shipping again after code changed since the last release, with no check
	// passing on that change: the remote run is being used to find out
	if last := m.lastRelease; m.released && e.St.lastCodeWriteSeq > last && !e.passedSince(e.St.lastCodeWriteSeq, "") {
		facts["kind"] = "unverified_change"
		return &Signal{Detector: "S5", Rule: "s5.release_without_preflight", Confidence: 0.85, Level: L1, Evidence: []int64{last, e.St.lastCodeWriteSeq}, Facts: facts}
	}
	if cmd, seq, ok := e.openUITiming(); ok {
		facts["kind"], facts["failing_cmd"] = "ui_timing", cmd
		return &Signal{Detector: "S5", Rule: "s5.release_without_preflight", Confidence: 0.8, Level: L1, Evidence: []int64{seq}, Facts: facts}
	}
	limit := e.Cfg.Detectors.S5.ReleasesPerHour
	now := ev.TS
	if limit <= 0 || now.IsZero() {
		return nil
	}
	n := 0
	for _, t := range m.releases {
		if now.Sub(t) < time.Hour {
			n++
		}
	}
	if n < limit {
		return nil
	}
	facts["count"], facts["per_hour"] = n, limit
	return &Signal{Detector: "S5", Rule: "s5.release_rate", Confidence: 0.9, Level: L1, Evidence: []int64{ev.Seq}, Facts: facts}
}

// reproduced reports whether the remote failure was checked locally: after
// it, on a changed workspace, a test run passed that covers it. When the CI
// output named failing tests, the run has to name each of their files (or be
// an expensive run); otherwise only an expensive run (the whole suite, or one
// as long as a full run) covers what CI ran. A small selected test passing is
// no evidence about a failure nobody located.
func (e *Engine) reproduced(ci *ciMark) bool {
	evs := e.St.Events
	for i := len(evs) - 1; i >= 0 && evs[i].Seq > ci.seq; i-- {
		ev := evs[i]
		if !ExecutedVerify(ev) || failing(ev) || (ci.ws != "" && ev.WSBefore == ci.ws) {
			continue
		}
		c := e.checkOf(ev)
		if e.wide(c) {
			return true
		}
		cmd := strings.Join(c.tests, " ") + " " + ev.CmdNorm
		if len(ci.pkgs) > 0 && coversPackages(cmd, ci.pkgs) {
			return true
		}
		if len(ci.tests) > 0 && coversTests(cmd, ci.tests) {
			return true
		}
		// a failing formatter or linter is reproduced by running it
		for _, t := range ci.tools {
			if t.MatchString(ev.CmdNorm) {
				return true
			}
		}
	}
	return false
}

// coversPackages reports whether a command runs every failed Go package:
// a package argument whose path ends the package's import path
// (./internal/live for github.com/x/y/internal/live).
func coversPackages(cmd string, pkgs []string) bool {
	var args []string
	for _, w := range strings.Fields(cmd) {
		w = strings.TrimSuffix(strings.TrimPrefix(w, "./"), "/")
		if w != "" && w != "..." && !strings.HasPrefix(w, "-") {
			args = append(args, w)
		}
	}
	for _, p := range pkgs {
		found := false
		for _, a := range args {
			if p == a || strings.HasSuffix(p, "/"+a) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// coversTests reports whether a command names the file of every test.
func coversTests(cmd string, tests []string) bool {
	for _, t := range tests {
		file := t
		if i := strings.Index(t, "::"); i > 0 {
			file = t[:i]
		}
		if !strings.Contains(cmd, file) {
			return false
		}
	}
	return true
}

// VerifiedSince reports whether a check passed after seq.
//
// The gate that holds a turn end open until the work is verified opens on
// this: a turn that ends while the change on disk has never passed a check
// is refused, and it stays refused until one passes.
func (e *Engine) VerifiedSince(seq int64) bool {
	if len(e.St.prodPaths) == 0 {
		// A positive change boundary without its paths is missing evidence.
		return seq <= 0 && e.passedSince(seq, "")
	}
	// The last successful write in observation order sets each path's
	// verification boundary, even when tool results arrive out of order.
	writes := make(map[string]*event.Event, len(e.St.prodPaths))
	for _, ev := range e.St.Events {
		if ev.Category == event.CatProduce && !ev.IsError {
			for _, changed := range ev.Paths {
				if e.St.prodPaths[changed] {
					writes[changed] = ev
				}
			}
		}
	}
	var lastCheck, parsed *event.Event
	var scope verification.Coverage
	var passed bool
	for p := range e.St.prodPaths {
		write := seq
		if last := writes[p]; last != nil {
			if !last.TS.IsZero() && last.TS.Before(e.VerificationStart) {
				continue
			}
			if last.Seq >= 0 {
				write = last.Seq
			}
		}
		covered := false
		for i := len(e.St.Events) - 1; i >= 0; i-- {
			ev := e.St.Events[i]
			if ev.Seq <= write {
				break
			}
			if ev.ExitCode == nil || *ev.ExitCode < 0 || ev.Background || ev.Tool != event.ToolShell {
				continue
			}
			var related bool
			if o := ev.Verification; o != nil && o.Version == "observed-check/1" && o.Source == "host_tool_result" {
				// Only the live host had the original working directory. A
				// restored summary cannot widen its sorted list of paths.
				_, related = slices.BinarySearch(o.RelatedPaths, p)
			} else {
				if parsed != ev {
					scope = verification.ParseCoverage(cmdOf(ev))
					parsed = ev
				}
				related = scope.CoversAt(p, e.Root, ev.Dir)
			}
			if !related {
				continue
			}
			// One suite can cover many paths. Only coverage depends on the path.
			if lastCheck != ev {
				lastCheck = ev
				passed = !failing(ev) && !ev.IsError && len(ev.FailedTests) == 0 && !verification.EmptyTestRun(ev.Text) &&
					(ev.Verification == nil || ev.Verification.State == "passed")
			}
			covered = passed
			break
		}
		if !covered {
			return false
		}
	}
	return true
}

// passedSince reports whether a check passed after seq on a workspace other
// than ws.
// PassedUnjudgedSince reports whether a check passed after seq that the
// coverage model cannot relate to any path (a Gradle build, a piped run).
// A check it can judge and found unrelated does not count.
func (e *Engine) PassedUnjudgedSince(seq int64) bool {
	evs := e.St.Events
	for i := len(evs) - 1; i >= 0 && evs[i].Seq > seq; i-- {
		ev := evs[i]
		if !ExecutedVerify(ev) {
			continue
		}
		// An older pass cannot release work whose later check failed.
		if failing(ev) || ev.IsError || len(ev.FailedTests) > 0 || ev.Verification != nil && ev.Verification.State != "passed" {
			return false
		}
		if !verification.EmptyTestRun(ev.Text) && !verification.Judges(cmdOf(ev)) {
			return true
		}
	}
	return false
}

func (e *Engine) passedSince(seq int64, ws string) bool {
	evs := e.St.Events
	for i := len(evs) - 1; i >= 0 && evs[i].Seq > seq; i-- {
		ev := evs[i]
		if ExecutedVerify(ev) && !failing(ev) && !verification.EmptyTestRun(ev.Text) && (ws == "" || ev.WSBefore != ws) {
			return true
		}
	}
	return false
}
