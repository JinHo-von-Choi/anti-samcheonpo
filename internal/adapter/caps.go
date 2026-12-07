// Package adapter declares what each agent's hook interface can do and probes
// the installed agent version.
package adapter

import (
	"context"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Caps is an adapter capability declaration.
type Caps struct {
	ChildToolIdentity bool `json:"child_tool_identity"`
	BlockChildStop    bool `json:"block_child_stop"`
	BlockPre          bool `json:"block_pre"`     // deny a tool call before it runs, with a reason
	InjectPre         bool `json:"inject_pre"`    // add context before a tool call
	InjectPost        bool `json:"inject_post"`   // add context next to a tool result
	BlockStop         bool `json:"block_stop"`    // refuse a stop and continue
	EndTurnPost       bool `json:"end_turn_post"` // end the turn from a post-tool hook, above other hooks
	PromptInject      bool `json:"prompt_inject"` // add context to a user prompt
	StatusLine        bool `json:"status_line"`   // persistent status line
	UserMessage       bool `json:"user_message"`  // show a message to the user (systemMessage)
	PostFailure       bool `json:"post_failure"`  // separate hook for failed tools carrying the error
	ExitInHook        bool `json:"exit_in_hook"`  // shell exit code is visible to hooks
	// SessionEndBudget is the longest a SessionEnd hook may take.
	SessionEndBudget time.Duration `json:"session_end_budget"`
	// FailClosed means a hook that prints nothing blocks the call; the client
	// must then always print an explicit allow.
	FailClosed bool `json:"fail_closed"`
}

// Tested records the agent versions whose hook payloads were captured and
// asserted (testdata/hooks/<agent>/). Outside this range runtime shape validation still applies;
// an absent tested range means observation-only.
type Tested struct {
	Min, Max string
}

// Profile is a capability declaration with its tested version range.
type Profile struct {
	Agent  string `json:"agent"`
	Caps   Caps   `json:"caps"`
	Tested Tested `json:"tested"`
}

// Profiles lists the agents with hook adapters.
var Profiles = map[string]Profile{
	// Deep Agents SDK 0.7.32: actual graph and isolated daemon tests cover
	// sync/async pre denial, bounded Stop continuation, usage accounting,
	// declarative child protection and explicit session close.
	"deepagents": {Agent: "deepagents", Tested: Tested{Min: "0.7.32", Max: "0.7.32"}, Caps: Caps{ChildToolIdentity: true, BlockChildStop: true, BlockPre: true, InjectPost: true, BlockStop: true, PostFailure: true, SessionEndBudget: time.Second}},
	"claude": {Agent: "claude", Tested: Tested{Min: "2.1.0", Max: "2.1.317"}, Caps: Caps{ChildToolIdentity: true, BlockChildStop: true,
		BlockPre: true, InjectPre: true, InjectPost: true, BlockStop: true, EndTurnPost: true, PromptInject: true,
		StatusLine: true, UserMessage: true, PostFailure: true, ExitInHook: true, SessionEndBudget: 30 * time.Second}},
	// Codex 0.160.0: payloads captured in testdata/hooks/codex. PostToolUse
	// carries the output as a plain string without the exit code; apply_patch
	// may have no PostToolUse; SessionEnd may take at most 3 seconds. Codex
	// 0.162.0 sends the same fields, tool names and call IDs. Codex 0.163.0
	// (testdata/hooks/codex/0.163.0) also sends a PostToolUse for apply_patch.
	// 0.166.0 real CLI capture confirms pre denial, post context, held Stop
	// continuation and apply_patch results (testdata/hooks/codex/0.166.0).
	"codex": {Agent: "codex", Tested: Tested{Min: "0.160.0", Max: "0.166.0"}, Caps: Caps{ChildToolIdentity: true, BlockChildStop: false,
		BlockPre: true, InjectPre: true, InjectPost: true, BlockStop: true, EndTurnPost: false, PromptInject: true,
		StatusLine: false, UserMessage: true, PostFailure: false, ExitInHook: false, SessionEndBudget: 3 * time.Second}},
	// opencode 1.18.34 through the forwarder plugin (plugins/opencode): a
	// thrown error blocks a call, tool output can be extended, a stop can
	// only be followed by one more prompt.
	"opencode": {Agent: "opencode", Tested: Tested{Min: "1.18.0", Max: "1.18.999"}, Caps: Caps{
		BlockPre: true, InjectPre: false, InjectPost: true, BlockStop: true, EndTurnPost: false, PromptInject: true,
		StatusLine: false, UserMessage: false, PostFailure: true, ExitInHook: true, SessionEndBudget: 3 * time.Second}},
	// Copilot CLI 1.0.101: payloads captured in testdata/hooks/copilot. The
	// agent states no tool call id, so a start event and its result are joined
	// by tool name and arrival order, and the shell exit code is prose in the
	// result text. The CLI honours a pre-tool deny and a post-tool
	// additionalContext. Copilot 1.0.103 and 1.0.104 send the same payloads and also
	// honours a userPromptSubmitted additionalContext and an agentStop block;
	// a held stop continues with the reason as the next prompt and the next
	// agentStop carries stop_hook_active, all verified with the real CLI.
	"copilot": {Agent: "copilot", Tested: Tested{Min: "1.0.101", Max: "1.0.104"}, Caps: Caps{
		BlockPre: true, InjectPost: true, BlockStop: true, PromptInject: true, PostFailure: true, ExitInHook: true, SessionEndBudget: 5 * time.Second}},
	// MiniMax Code 0.6.13: payloads captured in testdata/hooks/mcode through
	// ~/.minimax/hooks.json. The shell result states its exit code; a call
	// moved to the background answers with a placeholder and its result
	// arrives through task_output. A pre-tool block, a post-tool
	// additionalContext and a held stop were delivered by the real CLI.
	"mcode": {Agent: "mcode", Tested: Tested{Min: "0.6.13", Max: "0.6.13"}, Caps: Caps{
		BlockPre: true, InjectPost: true, BlockStop: true, PostFailure: true, ExitInHook: true, SessionEndBudget: 5 * time.Second}},
	"cursor": {Agent: "cursor", Tested: Tested{Min: "2026.10.19-6bbf2c4", Max: "2026.10.19-6bbf2c4"}, Caps: Caps{FailClosed: true, SessionEndBudget: 5 * time.Second}},
	// agy 1.3.0: payloads captured in testdata/hooks/agy. Pre-tool deny and
	// stop continuation verified with the real CLI; advice reaches the model
	// through PreInvocation injectSteps; results come from the transcript.
	// agy 1.4.8 (testdata/hooks/agy/1.4.8) names paths Path, states an edit as
	// Target and Replacement, and writes read and edit results to the
	// transcript like shell results.
	// 1.4.12 real host capture confirms SessionStart, pre deny, PreInvocation
	// advice and held Stop continuation; write_file now maps to Write.
	"agy": {Agent: "agy", Tested: Tested{Min: "1.3.0", Max: "1.4.12"}, Caps: Caps{
		BlockPre: true, InjectPre: false, InjectPost: false, BlockStop: true, PromptInject: true,
		StatusLine: false, UserMessage: false, PostFailure: true, ExitInHook: true, SessionEndBudget: 5 * time.Second}},
	// Hermes 0.21 through the forwarder plugin (plugins/hermes): pre_tool_call
	// blocks, transform_tool_result extends the tool result, pre_llm_call adds
	// context once per turn, pre_verify continues a turn that edited code.
	"hermes": {Agent: "hermes", Tested: Tested{Min: "0.21.0", Max: "0.21.999"}, Caps: Caps{
		BlockPre: true, InjectPre: false, InjectPost: true, BlockStop: true, EndTurnPost: false, PromptInject: true,
		StatusLine: false, UserMessage: false, PostFailure: true, ExitInHook: true, SessionEndBudget: 3 * time.Second}},
	// OpenClaw 2026.7 through the forwarder plugin (plugins/openclaw):
	// before_tool_call blocks, before_prompt_build adds context once per
	// turn, before_agent_finalize asks for one more pass. No hook changes the
	// tool result the model reads within a run (tool_result_persist only
	// rewrites the stored transcript), so advice waits for the next turn.
	"openclaw": {Agent: "openclaw", Tested: Tested{Min: "2026.7.0", Max: "2026.7.999"}, Caps: Caps{
		BlockPre: true, InjectPre: false, InjectPost: false, BlockStop: true, EndTurnPost: false, PromptInject: true,
		StatusLine: false, UserMessage: false, PostFailure: true, ExitInHook: true, SessionEndBudget: 3 * time.Second}},
}

// EvidencePaths describes declarations, independently of session delivery.
func EvidencePaths(agent string, c Caps) (exit, advice string) {
	exit = "unverified"
	switch {
	case agent == "agy", agent == "codex" && !c.ExitInHook:
		exit = "transcript_or_hook"
	case c.ExitInHook, c.PostFailure:
		exit = "hook"
	}
	switch {
	case c.InjectPost:
		advice = "tool_result"
	case c.PromptInject, c.InjectPre:
		advice = "next_request"
	default:
		advice = "unavailable"
	}
	return exit, advice
}

// ObserveOnly is used for unknown agents and untested versions.
var ObserveOnly = Caps{SessionEndBudget: time.Second}

var verRe = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)

// ParseVersion extracts a semantic version triple.
func ParseVersion(s string) ([3]int, bool) {
	m := verRe.FindStringSubmatch(s)
	if m == nil {
		return [3]int{}, false
	}
	var v [3]int
	for i := 0; i < 3; i++ {
		v[i], _ = strconv.Atoi(m[i+1])
	}
	return v, true
}

func cmpVer(a, b [3]int) int {
	for i := 0; i < 3; i++ {
		if a[i] != b[i] {
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}

// Resolve returns the capabilities of a known agent and whether its version
// lies in the range the captured fixtures cover. The version does not decide
// the capabilities: a release outside the range usually sends the same hook
// payloads, and the live daemon checks the payloads it actually receives
// (falling back to observation when they stop matching). Agents without a
// tested hook profile, and unknown agents, get observation only.
func Resolve(agent, version string) (Caps, bool) {
	p, ok := Profiles[agent]
	if !ok {
		return ObserveOnly, false
	}
	if p.Tested.Min == "" {
		return Observe(agent), false
	}
	return p.Caps, InTestedRange(agent, version)
}

// Observe is observation only, keeping how the agent fails when a hook times
// out.
func Observe(agent string) Caps {
	observe := ObserveOnly
	observe.FailClosed = Profiles[agent].Caps.FailClosed
	if budget := Profiles[agent].Caps.SessionEndBudget; budget > 0 {
		observe.SessionEndBudget = budget
	}
	return observe
}

// InTestedRange reports whether a version string lies in the range of the
// agent's captured hook fixtures.
func InTestedRange(agent, version string) bool {
	p, ok := Profiles[agent]
	if !ok || p.Tested.Min == "" {
		return false
	}
	if agent == "cursor" {
		return version == p.Tested.Min && version == p.Tested.Max
	}
	v, ok := ParseVersion(version)
	if !ok {
		return false
	}
	lo, _ := ParseVersion(p.Tested.Min)
	hi, _ := ParseVersion(p.Tested.Max)
	return cmpVer(v, lo) >= 0 && cmpVer(v, hi) <= 0
}

// ProbeVersion runs `<agent> --version` and returns the first line. The
// daemon probes off the hook path, so the timeout only has to cover slow
// starters: opencode 1.18 takes about 1.1s to print its version.
func ProbeVersion(agent string) string {
	if _, ok := Profiles[agent]; !ok {
		return ""
	}
	bin := agent
	if agent == "cursor" {
		bin = "cursor-agent"
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--version")
	cmd.WaitDelay = 50 * time.Millisecond
	var out versionOutput
	cmd.Stdout = &out
	err := cmd.Run()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.SplitN(string(out.data), "\n", 2)[0])
}

var probeTimeout = 3 * time.Second

type versionOutput struct{ data []byte }

func (w *versionOutput) Write(p []byte) (int, error) {
	n := len(p)
	if room := 4096 - len(w.data); room > 0 {
		w.data = append(w.data, p[:min(room, n)]...)
	}
	return n, nil
}
