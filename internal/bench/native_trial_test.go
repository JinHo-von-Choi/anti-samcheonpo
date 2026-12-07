package bench

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
)

func TestNativeTrialProfile(t *testing.T) {
	a := Arm{Agent: "codex", Monitor: "none", NativeNoHooks: true, Cmd: []string{"codex", "exec", "--json", "{prompt}"}}
	want := []string{"codex", "--disable", "hooks", "exec", "--json", "{prompt}"}
	if got, err := nativeTrialArgv(a, a.Cmd); err != nil || !slices.Equal(got, want) {
		t.Fatalf("got %v, %v", got, err)
	}
	a.Cmd = append(a.Cmd, "--enable=hooks")
	if _, err := nativeTrialArgv(a, a.Cmd); err == nil {
		t.Fatal("conflicting hooks option accepted")
	}
	a.Cmd = []string{"claude", "-p", "{prompt}"}
	a.Agent = "claude"
	want = []string{"claude", "--settings", `{"disableAllHooks":true}`, "-p", "{prompt}"}
	if got, err := nativeTrialArgv(a, a.Cmd); err != nil || !slices.Equal(got, want) {
		t.Fatalf("got %v, %v", got, err)
	}
	a.MonitorExecutable = "./samcheonpo"
	if _, err := nativeTrialArgv(a, a.Cmd); err == nil {
		t.Fatal("native arm started a monitor")
	}
}

func TestNativeTimingOnlyUsesThisLaunch(t *testing.T) {
	t0 := time.Now()
	s := &event.Session{StartedAt: t0.Add(-time.Hour), Events: []*event.Event{
		{TS: t0.Add(17 * time.Millisecond), Kind: event.KindPrompt},
		{TS: t0.Add(2 * time.Millisecond), Kind: event.KindPrompt},
		{TS: t0.Add(time.Hour), Kind: event.KindTool},
	}}
	timing := nativeTiming(s, t0, t0.Add(time.Second))
	if timing == nil || timing.PromptMS == nil || *timing.PromptMS != 2 || timing.SessionMS != nil || timing.ToolMS != nil {
		t.Fatalf("invalid native timings: %+v", timing)
	}
}

func TestNativeTimingSummaryRequiresIndependentHookEvidence(t *testing.T) {
	row := TrialResult{
		Arm: "native", Verified: true, TotalDurationMS: 120, DurationMS: 100,
		NativeHookDisableRequested: true, NativeHookEvidence: "unverified",
	}
	if summary := Summarize([]TrialResult{row}, "native")[0]; summary.TotalMSPerVerified != nil {
		t.Fatalf("unverified native timing became comparable: %+v", summary)
	}
	row.NativeHookEvidence = "verified_absent"
	absent := true
	row.NativeLedgerAbsent = &absent
	zero := 0
	row.HookAudit = &HookAuditObservation{Method: hookAuditMethod, ProfileSHA256: strings.Repeat("b", 64), ExecCalls: &zero}
	if summary := Summarize([]TrialResult{row}, "native")[0]; summary.TotalMSPerVerified != nil ||
		summary.AuditedAgentMSPerVerified == nil || *summary.AuditedAgentMSPerVerified != 100 {
		t.Fatalf("verified native timing missing: %+v", summary)
	}
}
