package live

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/contract"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/detect"
)

// RuleScopeLine names a one-line statement of the files a request names,
// added to the prompt the agent reads. A stated scope keeps coding agents
// from changing what nobody asked for, while instruction text that is
// always added costs tokens and buys nothing. So the line is added only
// when the request names files that exist, never under an accepted
// contract (the contract states the scope), and only when the user turns
// it on with rollout.recommend_rules; listed in shadow_rules by default,
// it adds nothing.
const RuleScopeLine = "s3.scope_line"

// scopeLine returns the line for a request, or "". Called with s.mu held.
func (s *Session) scopeLine(prompt string) string {
	if s.Cfg.Rollout.Mode == "shadow" || slices.Contains(s.Cfg.Rollout.ShadowRules, RuleScopeLine) || !s.caps.PromptInject {
		return ""
	}
	if s.c != nil && s.acc.State == contract.StateAccepted {
		return ""
	}
	var files []string
	for _, name := range detect.RequestTargets(prompt) {
		if !strings.ContainsAny(name, "./") || len(files) == 5 {
			continue
		}
		if _, err := os.Stat(filepath.Join(s.Root, name)); err == nil {
			files = append(files, name)
		}
	}
	if len(files) == 0 {
		return ""
	}
	list := strings.Join(files, ", ")
	return s.pick("[삼천포] 이번 요청이 이름을 든 대상: "+list+". 다른 파일을 바꿔야 하면 바꾸기 전에 알린다.",
		"[samcheonpo] The files this request names: "+list+". If another file needs to change, say so before changing it.")
}
