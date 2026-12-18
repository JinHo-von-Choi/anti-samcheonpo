package live

import "strings"

const CritiqueCwdPlaceholder = "{cwd}"
const CritiquePromptPlaceholder = "{prompt}"

// defaultCritiqueCommands run a model under the user's own login, without
// tools and session history, so the reviewer sees only what it is given.
var defaultCritiqueCommands = map[string][]string{
	"claude":  {"claude", "-p", "--model", "haiku", "--tools", "", "--no-session-persistence", "--disable-slash-commands", "--settings", `{"disableAllHooks":true}`},
	"codex":   {"codex", "exec", "--ephemeral", "--skip-git-repo-check", "-s", "read-only", "-"},
	"mcode":   {"mcode", "exec", "--cwd", CritiqueCwdPlaceholder, "--input", "-", "--permission", "off", "--timeout", "170s"},
	"agy":     {"agy", "-p", CritiquePromptPlaceholder, "--mode", "plan", "--sandbox", "--print-timeout", "170s"},
	"copilot": {"copilot", "-p", CritiquePromptPlaceholder, "-s"},
	"cursor":  {"cursor-agent", "-p", CritiquePromptPlaceholder, "--mode", "ask", "--output-format", "text", "--trust"},
}

// Agents with no entry use Claude: Hermes keeps its tools with any toolset
// filter, so text in a reviewed change could act through it; OpenClaw and
// OpenCode have no invocation that works without further setup. Any of them
// can be named in quality.critique.command.

// critiqueCommand picks the configured command, or the default for the agent
// doing the work, or Claude's.
func CritiqueCommand(configured []string, agent string) []string {
	if len(configured) > 0 {
		return configured
	}
	if argv, ok := defaultCritiqueCommands[strings.TrimSpace(agent)]; ok {
		return argv
	}
	return defaultCritiqueCommands["claude"]
}
