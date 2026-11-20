package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/config"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/lang"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/vocab"
)

// guideFiles are the instruction files an agent reads: the user's own and
// the project's.
func guideFiles(agent, project string) []string {
	h, _ := os.UserHomeDir()
	switch agent {
	case "claude":
		dir := filepath.Join(h, ".claude")
		if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
			dir = d
		}
		return []string{filepath.Join(dir, "CLAUDE.md"), filepath.Join(project, "CLAUDE.md")}
	case "codex":
		return []string{filepath.Join(codexHome(), "AGENTS.md"), filepath.Join(project, "AGENTS.md")}
	case "agy":
		return []string{filepath.Join(h, ".gemini", "GEMINI.md"), filepath.Join(project, "GEMINI.md")}
	}
	return nil
}

// addGuideFiles reports how the agent's instruction files read to a model:
// how many instructions they give, how many bans quote the phrase they ban,
// and which of their words the agent's answers also keep using. It reads
// the files and the saved word baseline and changes neither.
func addGuideFiles(r *doctorReport, agent, project string) {
	base, _ := vocab.Load(config.Home(), agent)
	for _, p := range guideFiles(agent, project) {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		g := vocab.Guide(string(b), base)
		state := "ok"
		msg := fmt.Sprintf(lang.T("%s: 지시 %d줄"), p, g.Directives)
		if g.QuotedBans > 0 {
			state = "warning"
			msg += fmt.Sprintf(lang.T(", 금지할 말을 인용한 줄 %d개 (인용한 말이 오히려 떠오른다; 쓸 말을 적는 편이 지켜진다)"), g.QuotedBans)
		}
		if len(g.Shared) > 0 {
			var ws []string
			for _, w := range g.Shared {
				ws = append(ws, fmt.Sprintf(lang.T("%s(지침 %d회, 답변 %d%%)"), w.Word, w.InGuide, int(w.AnswerRate*100+0.5)))
			}
			msg += lang.T(", 답변에도 자주 나오는 지침 낱말: ") + strings.Join(ws, ", ")
		} else if !base.Usable() && (agent == "claude" || agent == "codex") {
			msg += lang.T(", 답변 낱말 기준이 아직 없음 (다음 세션에서 데몬이 만든다)")
		}
		r.Checks = append(r.Checks, diagnostic{ID: "guide_file", State: state, Message: msg})
	}
}
