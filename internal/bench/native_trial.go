package bench

import (
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
)

// NativeTiming measures elapsed milliseconds from process launch using only
// timestamps actually present in the native transcript.
type NativeTiming struct {
	SessionMS *int64 `json:"session_ms,omitempty"`
	PromptMS  *int64 `json:"prompt_ms,omitempty"`
	ToolMS    *int64 `json:"tool_ms,omitempty"`
}

func nativeTrialArgv(a Arm, argv []string) ([]string, error) {
	if !a.NativeNoHooks {
		return argv, nil
	}
	if a.Monitor != "none" || a.MonitorExecutable != "" || a.MonitorRollout != "" ||
		a.RulePack != "" || a.RuleUnderTest != "" || len(a.RecommendRules) != 0 {
		return nil, errors.New("native_no_hooks requires monitor: none and no monitor configuration")
	}
	if len(argv) == 0 || len(a.Cmd) == 0 {
		return nil, errors.New("native_no_hooks requires a direct agent command")
	}
	base := strings.TrimSuffix(filepath.Base(argv[0]), ".exe")
	var flags []string
	switch {
	case a.Agent == "codex" && base == "codex":
		flags = []string{"--disable", "hooks"}
	case (a.Agent == "" || a.Agent == "claude") && base == "claude":
		flags = []string{"--settings", `{"disableAllHooks":true}`}
	default:
		return nil, errors.New("native_no_hooks supports direct Codex and Claude Code commands")
	}
	for _, arg := range a.Cmd[1:] {
		name, _, _ := strings.Cut(arg, "=")
		switch name {
		case "--settings", "--plugin-dir", "--enable", "--disable":
			return nil, errors.New("native_no_hooks manages hook and plugin overrides")
		}
	}
	out := append([]string{argv[0]}, flags...)
	return append(out, argv[1:]...), nil
}

func nativeTiming(s *event.Session, start, end time.Time) *NativeTiming {
	var t NativeTiming
	record := func(dst **int64, ts time.Time) {
		if ts.Before(start) || ts.After(end) {
			return
		}
		ms := ts.Sub(start).Milliseconds()
		if *dst == nil || ms < **dst {
			*dst = &ms
		}
	}
	record(&t.SessionMS, s.StartedAt)
	for _, ev := range s.Events {
		switch ev.Kind {
		case event.KindPrompt:
			record(&t.PromptMS, ev.TS)
		case event.KindTool:
			record(&t.ToolMS, ev.TS)
		}
	}
	if t.SessionMS == nil && t.PromptMS == nil && t.ToolMS == nil {
		return nil
	}
	return &t
}
