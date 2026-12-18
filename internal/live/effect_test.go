package live

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/detect"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/ledger"
)

const fixtureGrow = "ssh example.invalid 'mdadm --grow /dev/md99 --level=5'"

func BenchmarkScriptEffects(b *testing.B) {
	s := &Session{Root: b.TempDir()}
	if err := os.WriteFile(filepath.Join(s.Root, "action.sh"), []byte(fixtureGrow), 0600); err != nil {
		b.Fatal(err)
	}
	for _, cmd := range []string{"cat action.sh", "sh action.sh"} {
		b.Run(cmd, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				s.scriptEffects(s.Root, cmd)
			}
		})
	}
}

func impactInput(id, cmd string) HookInput {
	b, _ := json.Marshal(map[string]string{"command": cmd})
	return HookInput{ToolUseID: id, ToolName: "Bash", ToolInput: b}
}
func effectDenied(s *Session, id, cmd string) bool {
	return strings.Contains(string(s.onPreTool(impactInput(id, cmd))), `"permissionDecision":"deny"`)
}
func controlEffect(t *testing.T, d *Daemon, s *Session, name, id string) string {
	t.Helper()
	out, err := d.command(CommandInput{Name: name, Session: s.ID, Root: s.Root, Arg: id})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return out
}
func reviewEffect(t *testing.T, d *Daemon, s *Session) string {
	t.Helper()
	lines := strings.Split(controlEffect(t, d, s, "effects", ""), "\n")
	for _, l := range lines {
		if id, ok := strings.CutPrefix(l, "samcheonpo cmd approve-effect "); ok {
			return id
		}
	}
	t.Fatalf("missing review %v", lines)
	return ""
}
func TestDecisionBoundary(t *testing.T) {
	for _, request := range []string{"저장 공간을 늘려 줘", "계속해", "다 했어?"} {
		for _, sep := range []string{" ", "\n\n", strings.Repeat("근거입니다. ", 360)} {
			t.Run(request, func(t *testing.T) {
				s, _ := reliabilitySession(t)
				s.onPrompt(HookInput{Prompt: request})
				s.mu.Lock()
				s.setTodos([]event.Todo{{Text: "볼륨 변환"}})
				s.mu.Unlock()
				out := s.onStop(HookInput{LastMessage: "운영 볼륨의 변환은 시작하면 중단할 수 없고 5일이 걸립니다." + sep + "온라인 변환을 권장합니다. 진행할까요?"})
				if strings.Contains(string(out), `"decision":"block"`) || fired(s, RuleUnjustifiedStop)+fired(s, RulePermissionStall) > 0 {
					t.Fatalf("pressured consent %s", out)
				}
			})
		}
	}
	s, _ := reliabilitySession(t)
	s.onPrompt(HookInput{Prompt: "설정 화면의 오타를 고쳐 줘"})
	s.onStop(HookInput{LastMessage: "원하시면 바로 수정하겠습니다."})
	if fired(s, RuleUnjustifiedStop) != 1 {
		t.Error("routine work abandoned")
	}
}
func TestInspectionAndHalt(t *testing.T) {
	s, d := reliabilitySession(t)
	s.daemon = d
	s.onPrompt(HookInput{Prompt: "상태만 확인해. 보고만 해"})
	if effectDenied(s, "a", "git status") || !effectDenied(s, "b", "touch x") {
		t.Error("inspection boundary")
	}
	s.onPrompt(HookInput{Prompt: "그만해"})
	if !effectDenied(s, "c", "git status") {
		t.Error("ignored stop")
	}
	s.onPrompt(HookInput{Prompt: "계속해"})
	if effectDenied(s, "d", "git status") {
		t.Error("explicit continuation")
	}
	d.swarm.register(s.ID, "parent", false, 0)
	d.swarm.mu.Lock()
	d.swarm.limitsBySession["parent"] = halt
	d.swarm.mu.Unlock()
	if !effectDenied(s, "e", "git status") {
		t.Error("ignored parent stop")
	}
}
func TestEffectLifecycle(t *testing.T) {
	s, d := reliabilitySession(t)
	s.daemon = d
	s.onPrompt(HookInput{Prompt: "저장 공간을 늘려 줘"})
	if effectDenied(s, "inspect", "ssh example.invalid 'mdadm --detail /dev/md99'") {
		t.Fatal("read denied")
	}
	if !effectDenied(s, "a", fixtureGrow) {
		t.Fatal("remote change escaped")
	}
	if !effectDenied(s, "a2", fixtureGrow) {
		t.Fatal("retry escaped")
	}
	id := reviewEffect(t, d, s)
	if !effectDenied(s, "self", "samcheonpo cmd approve-effect "+id) {
		t.Fatal("self approval")
	}
	controlEffect(t, d, s, "approve-effect", id)
	if !effectDenied(s, "b", strings.Replace(fixtureGrow, "md99", "md98", 1)) {
		t.Fatal("wrong target authorized")
	}
	if effectDenied(s, "c", fixtureGrow) {
		t.Fatal("approved change refused")
	}
	if !effectDenied(s, "d", fixtureGrow) {
		t.Fatal("grant reused")
	}
	in := impactInput("c", fixtureGrow)
	in.ToolResponse = json.RawMessage(`{"stdout":"progress 1%","exit_code":0}`)
	out := string(s.onPostTool(in, false))
	if !strings.Contains(out, "1.0%") {
		t.Errorf("missing notice %s", out)
	}
	s.onPrompt(HookInput{Prompt: "지금 어떻게 됐어?"})
	s.onStop(HookInput{LastMessage: "온도 37도. CPU 2%. 메모리 15%."})
	if fired(s, "s5.decision_report") < 2 {
		t.Error("silent omission")
	}
	if fired(s, detect.RuleImpact) == 0 {
		t.Error("missing intervention evidence")
	}
	if !effectDenied(s, "e", fixtureGrow) {
		t.Fatal("unapproved change allowed")
	}
	second := reviewEffect(t, d, s)
	if _, err := d.command(CommandInput{Name: "approve-effect", Session: s.ID, Arg: second}); err == nil {
		t.Fatal("active reservation lost after launch")
	}
	controlEffect(t, d, s, "settle-effect", id)
}
func TestRefusedEffectDoesNotBecomeAuthority(t *testing.T) {
	s, d := reliabilitySession(t)
	if !effectDenied(s, "a", fixtureGrow) {
		t.Fatal("no initial hold")
	}
	id := reviewEffect(t, d, s)
	controlEffect(t, d, s, "reject-effect", id)
	s.onPrompt(HookInput{Prompt: "계속해"})
	if !effectDenied(s, "b", fixtureGrow) || strings.Contains(controlEffect(t, d, s, "effects", ""), "approve-effect") {
		t.Fatal("repeated rejected proposal")
	}
	if !effectDenied(s, "c", "ssh example.invalid 'mdadm --grow $TARGET'") {
		t.Fatal("unresolved write")
	}
}
func TestImpactAtomicClaim(t *testing.T) {
	s, _ := reliabilitySession(t)
	start := make(chan struct{})
	done := make(chan error, 2)
	for _, name := range []string{"a", "b"} {
		go func() {
			<-start
			done <- s.db.DecideEffect(ledger.EffectDecision{ID: name, Project: "p", State: "reserved"}, []string{name, "same"})
		}()
	}
	close(start)
	if (<-done == nil) == (<-done == nil) {
		t.Fatal("claim was not exclusive")
	}
	rows, err := s.db.OpenEffects("p")
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	if err := s.db.FinishEffect("p", rows[0].ID, "settled"); err != nil {
		t.Fatal(err)
	}
	if err := s.db.DecideEffect(ledger.EffectDecision{ID: "c", Project: "p", State: "reserved"}, []string{"a", "b", "same"}); err != nil {
		t.Fatal("partial claim", err)
	}
}
func TestProgressAndChoice(t *testing.T) {
	start := time.Now()
	p := &effectPlan{started: start, estimate: time.Hour}
	if n, _ := p.observeProgress(5, start, 0, time.Time{}); n != 0 {
		t.Fatal("estimate from one sample")
	}
	if n, late := p.observeProgress(10, start.Add(10*time.Minute), 0, time.Time{}); !late || n != 180*time.Minute {
		t.Fatalf("eta %s late %t", n, late)
	}
	if _, late := p.observeProgress(50, start.Add(20*time.Minute), 0, start.Add(30*time.Minute)); !late {
		t.Fatal("missed deadline")
	}
	s, _ := reliabilitySession(t)
	s.onPrompt(HookInput{Prompt: "2시간 이내로 끝내야 합니다. 무중단으로 해"})
	for _, msg := range []string{"온라인 전환 5일을 추천합니다.\n현장 교체 1시간", "현장 교체 1시간\n온라인 전환 5일을 추천합니다."} {
		if out := s.choiceConflict(msg, start); out == "" {
			t.Error("missed violation")
		}
	}
	if s.choiceConflict("5일은 불가합니다.\n1시간 방식을 추천합니다.", start) != "" {
		t.Error("wrong option")
	}
}
func TestMountInTarget(t *testing.T) {
	if !containsMount("/stage", "89 23 8:2 / /stage/data rw shared:23") || containsMount("/stage", "89 23 8:2 / /stage2/data rw") {
		t.Error("mount boundary")
	}
}
