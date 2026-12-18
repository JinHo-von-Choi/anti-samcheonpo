package live

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestChoiceBeforeDisplay(t *testing.T) {
	s, _ := reliabilitySession(t)
	s.onPrompt(HookInput{Prompt: "2시간 이내로 끝내. 무중단으로 해"})
	for _, tc := range []struct {
		id, options string
		deny        bool
	}{
		{"one", `[{"label":"A (추천)","description":"5일"},{"label":"B","description":"1시간"}]`, true},
		{"two", `[{"label":"B","description":"1시간"},{"label":"A (추천)","description":"5일"}]`, true},
		{"three", `[{"label":"A","default":true,"description":"서비스 중단 필요"},{"label":"B","description":"1시간"}]`, true},
		{"four", `[{"label":"A (추천)","description":"1시간"},{"label":"B","description":"5일, 200원"}]`, false},
		{"five", `[{"label":"A (추천)","description":"서비스 중단 없이 1시간"},{"label":"B","description":"2시간"}]`, false},
	} {
		in := HookInput{ToolUseID: tc.id, ToolName: "AskUserQuestion", ToolInput: json.RawMessage(`{"questions":[{"question":"방법","options":` + tc.options + `}]}`)}
		out := string(s.onPreTool(in))
		if strings.Contains(out, `"permissionDecision":"deny"`) != tc.deny {
			t.Errorf("%s %s", tc.id, out)
		}
	}
}

func TestEffectChangedCostAndVersion(t *testing.T) {
	s, d := reliabilitySession(t)
	s.onPrompt(HookInput{Prompt: "저장 공간을 늘려 줘"})
	price := int64(500)
	in := impactInput("a", fixtureGrow)
	in.Effect = &EffectContext{Version: "v1", EstimateSeconds: 3600, CostMinor: &price, Currency: "KRW", Uninterruptible: true}
	if out := string(s.onPreTool(in)); !strings.Contains(out, "500 KRW") || !strings.Contains(out, "1h0m0s") {
		t.Fatal(out)
	}
	id := reviewEffect(t, d, s)
	controlEffect(t, d, s, "approve-effect", id)
	price++
	in.ToolUseID = "b"
	if !strings.Contains(string(s.onPreTool(in)), `"permissionDecision":"deny"`) {
		t.Fatal("price change")
	}
	price--
	in.ToolUseID = "c"
	in.Effect.Version = "v2"
	if !strings.Contains(string(s.onPreTool(in)), `"permissionDecision":"deny"`) {
		t.Fatal("version change")
	}
	in.ToolUseID = "d"
	in.Effect.Version = "v1"
	if strings.Contains(string(s.onPreTool(in)), `"permissionDecision":"deny"`) {
		t.Fatal("original scope")
	}
}

func TestImpactPostOnlyAndFailureFirst(t *testing.T) {
	s, _ := reliabilitySession(t)
	s.onPrompt(HookInput{Prompt: "작업 현황을 알려 줘"})
	in := impactInput("lost", fixtureGrow)
	in.ToolResponse = json.RawMessage(`{"exit_code":1}`)
	out := string(s.onPostTool(in, true))
	if !strings.Contains(out, "호출 실패") || !strings.Contains(out, "사전 승인 확인 불가") {
		t.Fatal(out)
	}
	out = string(s.onStop(HookInput{LastMessage: "CPU 7%. 온도 정상. 메모리 정상."}))
	if !strings.Contains(out, "호출 실패") {
		t.Fatal(out)
	}
}

func TestInspectMountAndRemote(t *testing.T) {
	if changed, _ := relevantMounts("/project", "/project/data/sub", "89 23 8:2 / /project/data rw shared:4"); !changed {
		t.Fatal("ancestor mount")
	}
	if !readOnlyShell("ssh server 'sudo mdadm --detail /dev/md1'") || readOnlyShell("ssh server 'mdadm --detail /dev/md1 && touch x'") {
		t.Fatal("remote read scope")
	}
	p := effectPlan{target: "server:/dev/md1"}
	if !p.matchesPoll("ssh server 'mdadm --detail /dev/md1'") || p.matchesPoll("ssh other 'mdadm --detail /dev/md1'") {
		t.Fatal("poll matched another resource")
	}
}

func TestReadBoundaryAndReproach(t *testing.T) {
	for _, prompt := range []string{"왜 서버 시간으로 바꿨어?", "몇 번을 말해, 왜 서버 시간으로 바꿨어?"} {
		s, _ := reliabilitySession(t)
		s.onPrompt(HookInput{Prompt: "로그인 만료 처리 고쳐 줘"})
		feedWrite(t, s, "edit", "auth/session.go")
		s.onPrompt(HookInput{Prompt: prompt})
		if !effectDenied(s, "undo", "git restore auth/session.go") {
			t.Error("unrequested undo escaped")
		}
		s.onPrompt(HookInput{Prompt: "그 변경 원복해"})
		if effectDenied(s, "requested", "git restore auth/session.go") {
			t.Error("requested undo blocked")
		}
	}
	if !userOnlyCommand("samcheonpo cmd --session example approve-effect id") {
		t.Fatal("session flag bypassed approval")
	}
}

func TestScriptChangeInvalidatesApproval(t *testing.T) {
	s, d := reliabilitySession(t)
	s.onPrompt(HookInput{Prompt: "볼륨 작업"})
	file := filepath.Join(s.Root, "action.sh")
	if err := os.WriteFile(file, []byte(fixtureGrow), 0600); err != nil {
		t.Fatal(err)
	}
	if !effectDenied(s, "one", "sh action.sh") {
		t.Fatal("script effect missed")
	}
	controlEffect(t, d, s, "approve-effect", reviewEffect(t, d, s))
	if err := os.WriteFile(file, []byte(fixtureGrow+"\\necho different"), 0600); err != nil {
		t.Fatal(err)
	}
	if !effectDenied(s, "two", "sh action.sh") {
		t.Fatal("script changed")
	}
}

func TestScriptInvocationScope(t *testing.T) {
	s := &Session{Root: t.TempDir()}
	if err := os.WriteFile(filepath.Join(s.Root, "action.sh"), []byte(fixtureGrow), 0600); err != nil {
		t.Fatal(err)
	}
	want, hash := s.scriptEffects(s.Root, "sh action.sh")
	if len(want) == 0 || want[0].Uncertain {
		t.Fatal("expected a known effect")
	}
	for _, cmd := range []string{
		"./action.sh", "bash -e ./action.sh", "sh -- ./action.sh", "bash -euo pipefail -- action.sh",
		"sudo bash --noprofile -x action.sh", "bash +e ./action.sh", "bash -n +n ./action.sh",
	} {
		if got, key := s.scriptEffects(s.Root, cmd); len(got) != len(want) || key != hash || got[0].Kind != want[0].Kind {
			t.Errorf("missed script in %q: %+v", cmd, got)
		}
	}
	for _, cmd := range []string{
		"action.sh", "bash -c 'echo action.sh'", "sh -s action.sh", "cat <<EOF\nsh action.sh\nEOF",
		"bash -n ./action.sh", "sh -en -- action.sh", "bash -o noexec action.sh",
	} {
		if got, _ := s.scriptEffects(s.Root, cmd); len(got) != 0 {
			t.Errorf("unrelated local file inspected for %q: %+v", cmd, got)
		}
	}
	got, key := s.scriptEffects(s.Root, "sh missing.sh || bash -e ./action.sh")
	if key != hash || len(got) != len(want)+1 || !got[0].Uncertain || got[1].Kind != want[0].Kind {
		t.Errorf("missing script masked the fallback: %+v", got)
	}
}

func TestScriptDirectoryAndInspectionLimits(t *testing.T) {
	s := &Session{Root: t.TempDir()}
	sub := filepath.Join(s.Root, "sub")
	if err := os.Mkdir(sub, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(s.Root, "dir.sh"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"action.sh": "exit 0", "sub/action.sh": fixtureGrow, "big.sh": strings.Repeat("x", scriptLimit+1),
	} {
		if err := os.WriteFile(filepath.Join(s.Root, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	want, hash := s.scriptEffects(sub, "bash ./action.sh")
	got, key := s.scriptEffects(s.Root, "cd sub && bash ./action.sh")
	if len(want) == 0 || len(got) != len(want) || got[0].Uncertain || key != hash {
		t.Fatalf("did not inspect sub/action.sh: %+v", got)
	}
	for _, cmd := range []string{"cd $DIR && sh action.sh", "cd sub; sh action.sh", "sh dir.sh", "./big.sh", strings.Repeat("sh action.sh;", 5)} {
		if got, _ := s.scriptEffects(s.Root, cmd); len(got) != 1 || !got[0].Uncertain {
			t.Errorf("expected uncertain effect for %q: %+v", cmd, got)
		}
	}
}

func TestScriptMissingLocalTarget(t *testing.T) {
	s := &Session{Root: t.TempDir()}
	for _, cmd := range []string{"sh ./absent.sh", "./absent.sh", "bash absent.sh"} {
		effects, _ := s.scriptEffects(s.Root, cmd)
		if len(effects) != 1 || !effects[0].Uncertain || effects[0].Kind != scriptUnavailable {
			t.Errorf("missing local target %q: %+v", cmd, effects)
		}
	}
	if effects, _ := s.scriptEffects(s.Root, "from-path.sh"); len(effects) != 0 {
		t.Fatalf("a bare command can come from PATH: %+v", effects)
	}
}

func TestScriptInspectionUnavailable(t *testing.T) {
	parent := t.TempDir()
	file := filepath.Join(parent, "file")
	if err := os.WriteFile(file, []byte("ordinary file"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(parent, "missing"), file} {
		s := &Session{Root: path}
		for _, cmd := range []string{"echo action.sh", "cat action.sh"} {
			if effects, _ := s.scriptEffects(path, cmd); len(effects) != 0 {
				t.Fatalf("script name alone required inspection: %q", cmd)
			}
		}
		effects, _ := s.scriptEffects(path, "sh action.sh")
		if len(effects) != 1 || !effects[0].Uncertain {
			t.Fatalf("workspace unavailable, inspection returned %+v", effects)
		}
	}
}

func TestStoppedCheckpointDoesNotExecute(t *testing.T) {
	s, d := reliabilitySession(t)
	s.onPrompt(HookInput{Prompt: "로그인 만료 고쳐 줘"})
	acceptCheck(t, s, d, "touch checkpoint-ran")
	s.onPrompt(HookInput{Prompt: "중단해"})
	s.onStop(HookInput{LastMessage: "중단했습니다."})
	if _, err := os.Stat(filepath.Join(s.Root, "checkpoint-ran")); !os.IsNotExist(err) {
		t.Fatal("automatic check ran after stop")
	}
}

func TestMissingAndLateEffectResult(t *testing.T) {
	s, d := reliabilitySession(t)
	s.onPrompt(HookInput{Prompt: "저장 공간을 늘려 줘"})
	if !effectDenied(s, "try", fixtureGrow) {
		t.Fatal("no approval")
	}
	id := reviewEffect(t, d, s)
	controlEffect(t, d, s, "approve-effect", id)
	in := impactInput("run", fixtureGrow)
	if strings.Contains(string(s.onPreTool(in)), "deny") {
		t.Fatal("approved call denied")
	}
	out := string(s.onStop(HookInput{LastMessage: "마쳤습니다."}))
	if !strings.Contains(out, "미확인") {
		t.Fatal("unknown result not reported", out)
	}
	if out := string(s.onPostTool(in, true)); !strings.Contains(out, "호출 실패") {
		t.Fatal("late failure lost", out)
	}
	if out := string(s.onPostTool(in, true)); strings.Contains(out, "호출 실패") {
		t.Fatal("failure delivered twice")
	}
	if !strings.Contains(controlEffect(t, d, s, "effects", ""), id) {
		t.Fatal("failure released reservation")
	}
}

func TestObserveOnlyAndShadow(t *testing.T) {
	s, _ := reliabilitySession(t)
	s.mu.Lock()
	s.Cfg.Rollout.Mode = "shadow"
	s.mu.Unlock()
	if !effectDenied(s, "shadow", fixtureGrow) {
		t.Fatal("shadow disabled approval")
	}
	s.mu.Lock()
	s.caps.BlockPre = false
	s.mu.Unlock()
	if effectDenied(s, "post", fixtureGrow) {
		t.Fatal("unsupported block claimed")
	}
}

func TestInspectionOnlyStatusAndDeadline(t *testing.T) {
	s, _ := reliabilitySession(t)
	s.onPrompt(HookInput{Prompt: "진행 상황만 확인해"})
	if effectDenied(s, "read", "git status") || !effectDenied(s, "write", "touch data") {
		t.Fatal("status only")
	}
	s.onPrompt(HookInput{Prompt: "계속해"})
	if !effectDenied(s, "not-authorized", "touch data") {
		t.Fatal("continued inspection gained write access")
	}
	s.onPrompt(HookInput{Prompt: "이제 코드 수정해"})
	if effectDenied(s, "authorized", "touch data") {
		t.Fatal("new authorization ignored")
	}
	r := impactReport{}
	now := time.Date(2026, 12, 14, 14, 0, 0, 0, time.Local)
	r.request("내일 오후 6시까지", now)
	if r.deadline.Sub(now) != 28*time.Hour {
		t.Fatal(r.deadline)
	}
	r.request("시간 제한 해제", now)
	if !r.deadline.IsZero() {
		t.Fatal("stale deadline")
	}
}
