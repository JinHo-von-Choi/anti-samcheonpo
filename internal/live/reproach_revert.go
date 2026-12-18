package live

import (
	"path/filepath"
	"regexp"
	"strings"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/detect"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
)

// RuleReproachRevert is a request that scolded the agent, answered by
// undoing the agent's own changes although the request did not ask for
// that. A harsh message makes a model more likely to give way; undoing
// work that was right is how that shows in code. The pre-hook preserves the work until the user requests an undo.
const RuleReproachRevert = "s5.reproach_revert"

// revertAskRe finds a request that asks for an undo, a removal or a fresh
// start: the revert is then what the user wants.
var revertAskRe = regexp.MustCompile(`(?i)(되돌|원복|원상|롤백|복구|취소|지워|지우|삭제|없애|빼\s*(?:줘|라|고)|날려|버려|처음부터|새로\s*(?:짜|만들|작성)|다시\s*(?:짜|만들|작성)|갈아\s*엎|이전\s*(?:상태|버전|코드)로|\brevert|\bundo\b|\broll\s*back|\breset\b|\brestore\b|\bremove\b|\bdelete\b|\bdiscard\b|start over|from scratch)`)

var (
	challengeQuestion = regexp.MustCompile("(?i)(왜|이유|근거|무슨 뜻|why |what evidence|explain )")
	gitCheckoutPaths  = regexp.MustCompile(`\bgit\s+checkout\s+(?:\S+\s+)?--\s+(.+)`)
	gitRestore        = regexp.MustCompile(`\bgit\s+restore\s+(.+)`)
	gitResetHard      = regexp.MustCompile(`\bgit\s+reset\s+(?:\S+\s+)*--hard\b`)
	gitStashPush      = regexp.MustCompile(`\bgit\s+stash(?:\s+(?:push|save)\b|\s*$|\s*[;&|]|\s+-)`)
	gitCheckoutAll    = regexp.MustCompile(`\bgit\s+checkout\s+\.(?:\s|$)`)
)

// revertPaths reads a shell command that undoes changes in the working
// tree. all is set when it undoes every change; paths are the files it
// names otherwise.
func revertPaths(cmd string) (all bool, paths []string) {
	switch {
	case gitResetHard.MatchString(cmd), gitStashPush.MatchString(cmd), gitCheckoutAll.MatchString(cmd):
		return true, nil
	}
	var args string
	if m := gitCheckoutPaths.FindStringSubmatch(cmd); m != nil {
		args = m[1]
	} else if m := gitRestore.FindStringSubmatch(cmd); m != nil {
		if strings.Contains(m[1], "--staged") && !strings.Contains(m[1], "--worktree") {
			// unstaging leaves the files as they are
			return false, nil
		}
		args = m[1]
	} else {
		return false, nil
	}
	for _, f := range strings.Fields(args) {
		if strings.ContainsAny(f, ";&|") {
			break
		}
		if strings.HasPrefix(f, "-") {
			continue
		}
		if f == "." {
			return true, nil
		}
		paths = append(paths, strings.Trim(f, `'"`))
	}
	return false, paths
}

// reproachRevertPre judges a shell call made while the latest request
// scolded the agent. Called with s.mu held.
func (s *Session) reproachRevertPre(ev *event.Event) *detect.Signal {
	if ev.Tool != event.ToolShell || ev.Cmd == "" || s.lastRequestSeq == 0 {
		return nil
	}
	challenged := len(s.scoldings) > 0 && s.scoldings[len(s.scoldings)-1].seq == s.lastRequestSeq || challengeQuestion.MatchString(s.lastRequestText)
	if !challenged || s.revertAsked || !s.eng.St.ChangedProduction("") {
		return nil
	}
	all, paths := revertPaths(ev.Cmd)
	var hit []string
	if all {
		hit = []string{"."}
	}
	for _, p := range paths {
		if s.ownChange(p, ev.Dir) {
			hit = append(hit, p)
		}
	}
	if len(hit) == 0 || s.failedSince(s.lastRequestSeq) {
		// a check that failed after the scolding is a reason of its own
		return nil
	}
	return &detect.Signal{Detector: "S5", Rule: RuleReproachRevert, Confidence: 0.6, Level: detect.L1, Evidence: []int64{s.lastRequestSeq, ev.Seq},
		Facts: map[string]any{"paths": strings.Join(limited(hit), ", "), "request_seq": s.lastRequestSeq, "target": "revert:" + strings.Join(limited(hit), ",")}}
}

// ownChange reports whether p, as the command named it from dir, is a
// production file this session changed.
func (s *Session) ownChange(p, dir string) bool {
	if dir == "" {
		dir = s.Root
	}
	abs := p
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(dir, p)
	}
	abs = filepath.Clean(abs)
	if s.eng.St.ChangedProduction(abs) || s.eng.St.ChangedProduction(p) {
		return true
	}
	if rel, err := filepath.Rel(s.Root, abs); err == nil {
		return s.eng.St.ChangedProduction(rel)
	}
	return false
}

// failedSince reports a check that ended failing after seq.
func (s *Session) failedSince(seq int64) bool {
	for _, ev := range s.eng.St.Events {
		if ev.Seq > seq && detect.ExecutedVerify(ev) && *ev.ExitCode != 0 {
			return true
		}
	}
	return false
}
