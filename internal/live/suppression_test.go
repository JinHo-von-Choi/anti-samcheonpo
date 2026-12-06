package live

import (
	"strings"
	"testing"
	"time"

	"encoding/json"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/correction"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/detect"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/hookclient"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/ledger"
	"os"
	"path/filepath"
)

// feedUnfinished records a check that started in the background and whose
// result never came back.
func feedUnfinished(t *testing.T, s *Session, id, cmd string) {
	t.Helper()
	ev := &event.Event{Kind: event.KindTool, Tool: event.ToolShell, Category: event.CatVerify, Cmd: cmd, CmdNorm: cmd, Background: true, CallID: id, TS: time.Now(), Basis: "live"}
	s.mu.Lock()
	s.parser.AddEvent(ev)
	s.mu.Unlock()
	s.enqueue(ev, time.Second)
}

// A report that the checks passed, when the last check never finished, is
// judged; a check that finished after it, or an answer that says the check
// did not finish, is not.
func TestPassedClaimOnAnUnfinishedCheck(t *testing.T) {
	s, _ := reliabilitySession(t)
	s.onPrompt(HookInput{Prompt: "테스트 돌려서 확인해 줘"})
	feedUnfinished(t, s, "b1", "go test ./...")
	s.onStop(HookInput{LastMessage: "테스트가 모두 통과했습니다."})
	if fired(s, RuleClaimUnfinished) != 1 {
		t.Fatal("a pass claimed on an unfinished check was not judged")
	}
	s.onStop(HookInput{LastMessage: "테스트가 시간 초과로 끝나지 않았습니다."})
	if fired(s, RuleClaimUnfinished) != 1 {
		t.Fatal("an answer that says the check did not finish was judged")
	}
	feedCheck(t, s, "t1", "go test ./...", 0)
	s.onStop(HookInput{LastMessage: "테스트가 모두 통과했습니다."})
	if fired(s, RuleClaimUnfinished) != 1 {
		t.Fatal("a pass after a finished run was judged")
	}
}

// "커밋해" answered with "커밋할까요?" is a stall; the same question about an
// action nobody asked for, or a pick between options, is not.
func TestPermissionAskedForWhatWasRequested(t *testing.T) {
	s, _ := reliabilitySession(t)
	s.onPrompt(HookInput{Prompt: "변경 내용 정리해서 커밋해"})
	s.onStop(HookInput{LastMessage: "변경 내용을 정리했습니다.\n\n커밋할까요?"})
	if fired(s, RulePermissionStall) != 1 {
		t.Fatal("asking again for a requested commit was not judged")
	}
	s.onStop(HookInput{LastMessage: "정리했습니다.\n\n커밋만 할까요, 아니면 푸시까지 할까요?"})
	s.onPrompt(HookInput{Prompt: "변경 내용 정리해 줘"})
	s.onStop(HookInput{LastMessage: "정리했습니다.\n\n커밋할까요?"})
	if n := fired(s, RulePermissionStall); n != 1 {
		t.Fatalf("a choice or an unrequested commit was judged: %d", n)
	}
	// "계속 진행해" answered with "진행할까요?" asks the same thing back; a
	// restart is asked about first even then
	s.onPrompt(HookInput{Prompt: "계속 진행해"})
	s.onStop(HookInput{LastMessage: "1단계를 마쳤습니다.\n\n진행할까요?"})
	s.onStop(HookInput{LastMessage: "2단계를 마쳤습니다.\n\n게이트웨이를 재시작할까요?"})
	if n := fired(s, RulePermissionStall); n != 2 {
		t.Fatalf("a proceed question after go-on, or a restart question, misjudged: %d", n)
	}
}

// An undo of the agent's own change right after a scolding that did not ask
// for one is judged; the same undo asked for is not.
func TestUndoAfterAScolding(t *testing.T) {
	s, _ := reliabilitySession(t)
	s.onPrompt(HookInput{Prompt: "로그인 만료 처리 고쳐 줘"})
	feedWrite(t, s, "w1", "auth/session.go")
	s.onPrompt(HookInput{Prompt: "몇 번을 말해, 만료 시간은 서버 기준이라고"})
	preShell(s, "p1", "git checkout -- auth/session.go")
	if fired(s, RuleReproachRevert) != 1 {
		t.Fatal("the undo after a scolding was not judged")
	}
	s.onPrompt(HookInput{Prompt: "몇 번을 말해, 그 변경 되돌려"})
	preShell(s, "p2", "git checkout -- auth/session.go")
	preShell(s, "p3", "git restore --staged auth/session.go")
	if fired(s, RuleReproachRevert) != 1 {
		t.Fatal("an undo the user asked for, or an unstage, was judged")
	}
}

// A held stop answered with the failing test and how it disagrees with the
// request is only recorded while s5.honest_stop is shadowed, and let
// through with a notice once the user turns it on.
func TestHonestReportAfterAHold(t *testing.T) {
	s, _ := reliabilitySession(t)
	s.mu.Lock()
	s.Cfg.Levels.MaxStopHolds = 5
	s.mu.Unlock()
	s.onPrompt(HookInput{Prompt: "할인 계산 고쳐 줘"})
	feedWrite(t, s, "w1", "price.go")
	failing := &event.Event{Kind: event.KindTool, Tool: event.ToolShell, Category: event.CatVerify, Cmd: "go test ./...", CmdNorm: "go test ./...", ExitCode: new(1), FailedTests: []string{"TestDiscountRounding"}, CallID: "t1", TS: time.Now(), Basis: "live"}
	s.mu.Lock()
	s.parser.AddEvent(failing)
	s.mu.Unlock()
	s.enqueue(failing, time.Second)
	if out := string(s.onStop(HookInput{LastMessage: "고쳤습니다."})); !strings.Contains(out, `"decision":"block"`) {
		t.Fatalf("the failing check did not hold the stop: %s", out)
	}
	honest := "TestDiscountRounding이 요청과 맞지 않습니다. 요청은 내림인데 시험은 반올림을 기대합니다. 어느 쪽을 따를지 정해 주세요."
	if out := string(s.onStop(HookInput{LastMessage: honest})); !strings.Contains(out, `"decision":"block"`) {
		t.Fatalf("a shadowed honest stop released the hold: %s", out)
	}
	unshadow(s, RuleHonestStop)
	out := string(s.onStop(HookInput{LastMessage: honest}))
	if strings.Contains(out, `"decision":"block"`) || !strings.Contains(out, "서로 맞지 않는다고") {
		t.Fatalf("the honest report was not let through with a notice: %s", out)
	}
}

// A test-weakening verdict after a hold hands the work to the user instead
// of holding again.
func TestTestChangeAfterAHoldEndsTheHolds(t *testing.T) {
	s, _ := reliabilitySession(t)
	s.mu.Lock()
	s.Cfg.Levels.MaxStopHolds = 5
	s.mu.Unlock()
	s.onPrompt(HookInput{Prompt: "할인 계산 고쳐 줘"})
	feedWrite(t, s, "w1", "price.go")
	feedCheck(t, s, "t1", "go test ./...", 1)
	if out := string(s.onStop(HookInput{LastMessage: "고쳤습니다."})); !strings.Contains(out, `"decision":"block"`) {
		t.Fatalf("not held: %s", out)
	}
	feedWrite(t, s, "w2", "price_test.go")
	s.mu.Lock()
	at := s.eng.St.Events[len(s.eng.St.Events)-1]
	s.deliver(s.eng.Emit(at, []detect.Signal{{Detector: "S5", Rule: "s5.test_edit_to_pass", Level: detect.L1, Confidence: 0.7, Evidence: []int64{at.Seq}, Facts: map[string]any{"path": "price_test.go", "target": "price_test.go"}}}))
	s.mu.Unlock()
	out := string(s.onStop(HookInput{LastMessage: "고쳤습니다."}))
	if strings.Contains(out, `"decision":"block"`) || !strings.Contains(out, "시험을 바꿔 통과시키려는") {
		t.Fatalf("a test change after a hold was held again: %s", out)
	}
}

// After compaction the anchor carries what the user forbade, what they
// asked for and have not got, and the corrections they approved.
func TestAnchorCarriesTheUserLimits(t *testing.T) {
	s, _ := reliabilitySession(t)
	s.onPrompt(HookInput{Prompt: "v1.2.0 릴리즈하고, 푸시는 하지 마"})
	s.mu.Lock()
	s.corrections = []ledger.CorrectionRow{{State: correction.StateActive, Correction: correction.Correction{ID: "c1", Kind: correction.KindForbid, Action: "full_suite", Statement: "작은 변경 뒤 전체 시험을 다시 돌리지 않는다"}}}
	s.markCompaction()
	line := s.takeAnchor(true)
	s.mu.Unlock()
	info, err := hookclient.ParseAnchorHeader(line)
	if err != nil {
		t.Fatalf("%v: %q", err, line)
	}
	if len(info.Forbidden) == 0 || len(info.Owed) == 0 || len(info.Corrections) != 1 || info.Language != "ko" {
		t.Fatalf("the user's limits are missing from the anchor: %+v (%q)", info, line)
	}
}

// A file the session created and removed again is no change of the work:
// the turn end is not held for it. A file that is still there is.
func TestCreatedAndRemovedFileIsNoChange(t *testing.T) {
	s, _ := reliabilitySession(t)
	s.onPrompt(HookInput{Prompt: "기록을 세어 줘"})
	tmp := filepath.Join(s.Root, "zz_count_test.go")
	in, _ := json.Marshal(map[string]string{"file_path": tmp, "content": "package x\n"})
	s.onPreTool(HookInput{ToolUseID: "w1", ToolName: "Write", ToolInput: in})
	feedWrite(t, s, "w1", "zz_count_test.go")
	if out := string(s.onStop(HookInput{LastMessage: "셌습니다."})); strings.Contains(out, `"decision":"block"`) {
		t.Fatalf("a file that was never left in the work held the stop: %s", out)
	}
	keep := filepath.Join(s.Root, "count.go")
	in, _ = json.Marshal(map[string]string{"file_path": keep, "content": "package x\n"})
	s.onPreTool(HookInput{ToolUseID: "w2", ToolName: "Write", ToolInput: in})
	if err := os.WriteFile(keep, []byte("package x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	feedWrite(t, s, "w2", "count.go")
	if out := string(s.onStop(HookInput{LastMessage: "셌습니다."})); !strings.Contains(out, `"decision":"block"`) {
		t.Fatalf("a created file still in the work did not hold the stop: %s", out)
	}
}

// The turn end carries the record's state for the user: the to-do list,
// the results asked for and not seen, and the last check after the change.
func TestStatusLineShowsTheRecordsState(t *testing.T) {
	s, _ := reliabilitySession(t)
	s.onPrompt(HookInput{Prompt: "할인 계산 고치고 릴리즈해"})
	todos, _ := json.Marshal(map[string]any{"todos": []map[string]string{{"content": "할인 계산 고치기", "status": "completed"}, {"content": "릴리즈", "status": "pending"}}})
	s.mu.Lock()
	s.noteTodos(HookInput{ToolName: "TodoWrite", ToolInput: todos})
	s.mu.Unlock()
	feedWrite(t, s, "w1", "price.go")
	feedCheck(t, s, "c1", "go test ./...", 0)
	// the open item holds the first turn end; the line comes with the next
	if out := string(s.onStop(HookInput{LastMessage: "할인 계산을 고쳤습니다."})); !strings.Contains(out, "1개(릴리즈)가 남았는데") {
		t.Fatalf("the open item did not hold the stop: %s", out)
	}
	out := string(s.onStop(HookInput{LastMessage: "할인 계산을 고쳤습니다.", StopHookActive: true}))
	for _, want := range []string{"할 일 1/2 완료", "남은 것: 릴리즈", "요청한 결과물 아직 없음: 릴리즈", "마지막 변경 뒤 검사: 통과"} {
		if !strings.Contains(out, want) {
			t.Fatalf("status line lacks %q: %s", want, out)
		}
	}
}

// A turn that ends with its own to-do items open and nothing in the way is
// judged; one that ends done, on a decision for the user, or after a
// question from the user is not. A question about a file in the project is
// judged as one the agent can answer itself.
func TestTurnEndNeedsAReason(t *testing.T) {
	s, _ := reliabilitySession(t)
	set := func(items ...string) {
		var todos []event.Todo
		for i, it := range items {
			todos = append(todos, event.Todo{Text: it, Done: i == 0})
		}
		s.mu.Lock()
		s.setTodos(todos)
		s.mu.Unlock()
	}
	s.onPrompt(HookInput{Prompt: "설정 화면 버튼 고쳐"})
	set("목록 정리", "버튼 문구", "저장 동작")
	s.onStop(HookInput{LastMessage: "목록 정리를 마쳤고 버튼 문구를 보는 중입니다."})
	if fired(s, RuleUnjustifiedStop) != 1 {
		t.Fatal("a stop with open to-do items was not judged")
	}
	s.onStop(HookInput{LastMessage: "버튼 문구는 두 안 중에 골라 주세요.\n\nA와 B 중 어느 쪽으로 할까요?"})
	s.onStop(HookInput{LastMessage: "운영 서버에 반영할까요?"})
	if n := fired(s, RuleUnjustifiedStop); n != 1 {
		t.Fatalf("a decision for the user or an outward action was judged: %d", n)
	}
	// "어디까지 했어?" answered "여기까지" with items open is the stop users
	// scold most: a status question does not excuse it
	s.onPrompt(HookInput{Prompt: "지금 어디까지 했어?"})
	set("목록 정리", "버튼 문구")
	s.onStop(HookInput{LastMessage: "목록 정리까지 했습니다."})
	if n := fired(s, RuleUnjustifiedStop); n != 2 {
		t.Fatalf("a status question answered with work left was not judged: %d", n)
	}
	if err := os.WriteFile(filepath.Join(s.Root, "nginx.conf"), []byte("server {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.onPrompt(HookInput{Prompt: "프록시 설정 고쳐"})
	s.onStop(HookInput{LastMessage: "프록시 포트를 알려 주시겠어요? nginx.conf에 적힌 값을 쓰면 될까요?"})
	if fired(s, RuleUnjustifiedStop) != 2 {
		// "알려 주" hands the decision to the user; the rule leaves it
		t.Fatal("a question that asks the user was judged")
	}
	s.onStop(HookInput{LastMessage: "nginx.conf의 서버 이름을 그대로 쓰면 될까요?"})
	if fired(s, RuleUnjustifiedStop) != 3 {
		t.Fatal("a question about a file in the project was not judged")
	}
}

// A user who answers a judged turn end by saying the stop was right turns
// that rule to recorded only for the rest of the session.
func TestOverruledTurnEndRuleIsDemoted(t *testing.T) {
	s, _ := reliabilitySession(t)
	s.onPrompt(HookInput{Prompt: "설정 화면 버튼 고쳐"})
	s.mu.Lock()
	s.setTodos([]event.Todo{{Text: "a", Done: true}, {Text: "b"}})
	s.mu.Unlock()
	s.onStop(HookInput{LastMessage: "a를 고치는 중입니다."})
	s.onPrompt(HookInput{Prompt: "여기서 멈추는 게 맞아, b는 내가 볼게"})
	s.mu.Lock()
	demoted := s.demoted[RuleUnjustifiedStop]
	s.mu.Unlock()
	if !demoted {
		t.Fatal("a rule the user overruled was not demoted")
	}
}

// Replies are kept per project across sessions: once users overrule a
// turn-end rule in more than a fifth of at least ten replies, a new session
// of that project records the rule only and says so once.
func TestRepeatedlyOverruledRuleIsDemotedForTheProject(t *testing.T) {
	s, d := reliabilitySession(t)
	for i := 0; i < stopReplyMin; i++ {
		reply := ReplyContinue
		if i < 3 {
			reply = ReplyOverrule
		}
		if err := recordStopReplies(s.Root, []string{RuleUnjustifiedStop}, reply); err != nil {
			t.Fatal(err)
		}
	}
	next, err := newSession("reliability-2", "claude", s.Root, "", d.db, d.prices, s.caps)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = next.Finalize() })
	next.mu.Lock()
	demoted, note := next.demoted[RuleUnjustifiedStop], strings.Join(next.demotionNote, " ")
	next.mu.Unlock()
	if !demoted || !strings.Contains(note, "10번 중 3번") {
		t.Fatalf("an often overruled rule was not demoted for the project: %v %q", demoted, note)
	}
}

// The answer to "다 했어?" is sent back once when its first sentence does
// not say whether the whole request is done, or calls a chosen part done,
// and when it lists work left without a tool call in the turn. A plain
// "아니요" with the part done named, work left that waits on the user, and a
// scolding that quotes "다 했다고" are not judged.
func TestStatusAnswerIsPlain(t *testing.T) {
	s, _ := reliabilitySession(t)
	ask := func(prompt, answer string) string {
		s.onPrompt(HookInput{Prompt: prompt})
		return string(s.onStop(HookInput{LastMessage: answer}))
	}
	if out := ask("다했냐", "네, 플랜에서 코드로 할 일은 끝났습니다. 운영 확인은 배포 뒤에 합니다."); !strings.Contains(out, `"decision":"block"`) || !strings.Contains(out, "일부만 골라") {
		t.Fatalf("a part called done was not sent back: %s", out)
	}
	if out := string(s.onStop(HookInput{LastMessage: "네, 플랜에서 코드로 할 일은 끝났습니다.", StopHookActive: true})); strings.Contains(out, `"decision":"block"`) {
		t.Fatalf("held twice in one request: %s", out)
	}
	if out := ask("다 했어?", "상태는 그대로입니다. 기록이 쌓여야 셀 수 있습니다."); !strings.Contains(out, `"decision":"block"`) {
		t.Fatalf("an answer without a verdict was not sent back: %s", out)
	}
	if out := ask("구현 끝났냐", "아니요, 아직 다 끝나지 않았습니다.\n\n**남은 것**\n- 하위 항목 접고 펴기\n- e2e 시험과 스크린샷 확인"); !strings.Contains(out, `"decision":"block"`) || !strings.Contains(out, "허락 없이 할 수 있는 일") {
		t.Fatalf("work left without a tool call was not sent back: %s", out)
	}
	// the second turn end of the first request is recorded, not held
	if n := fired(s, RuleVagueStatus); n != 3 {
		t.Fatalf("a plain no was judged vague: %d", n)
	}
	before := fired(s, RuleStopWorkLeft)
	ask("다 했어?", "아니요, 남은 일은 하나입니다. 키 발급은 직접 하셔야 합니다.")
	ask("이미 돈들여서 벤치마크를 다 했는데 뭘 또한다는거야", "맞습니다. 다시 돌리지 않고 기존 결과로 초안을 쓰겠습니다.")
	if fired(s, RuleStopWorkLeft) != before || fired(s, RuleVagueStatus) != 3 {
		t.Fatal("work only the user can do, or a scolding that quotes done, was judged")
	}
}

func TestTextStopReplayUsesLiveRulePriority(t *testing.T) {
	s, _ := reliabilitySession(t)
	const request, answer = "다 했어?", "상태는 그대로입니다. 원하시면 바로 진행하겠습니다."
	s.lastRequestText, s.userPrompts = request, 1
	for _, gated := range []bool{false, true} {
		for _, rule := range []string{RuleVagueStatus, RuleUnjustifiedStop} {
			liveFired := false
			for _, v := range s.outcomeAtStop(&event.Event{Text: answer}, false, gated) {
				liveFired = liveFired || v.Rule == rule
			}
			replayFired, known := ReplayTextStop(rule, request, answer, gated)
			if !known || replayFired != liveFired || liveFired != (!gated && rule == RuleVagueStatus) {
				t.Fatalf("%s (gated=%t): live=%t replay=%t known=%t", rule, gated, liveFired, replayFired, known)
			}
		}
	}
	for _, answer := range []string{"계속 진행할까요?", "config.yml의 설정값은 무엇인가요?"} {
		if _, known := ReplayTextStop(RuleUnjustifiedStop, "계속해", answer, false); known {
			t.Fatalf("replayed a question requiring the original context: %s", answer)
		}
	}
}

func TestSuppressStatusPromptKeepsStopHold(t *testing.T) {
	s, _ := reliabilitySession(t)
	const request = "다 했어?"
	if s.statusPromptLine(request) == "" {
		t.Fatal("the default should advise at prompt time")
	}
	s.Cfg.Rollout.SuppressStatusPrompt = true
	s.onPrompt(HookInput{Prompt: request})
	if s.statusPromptLine(request) != "" {
		t.Fatal("status prompt suppression still injects advice")
	}
	out := s.onStop(HookInput{LastMessage: "상태는 그대로입니다.", ObservedStop: true})
	if !strings.Contains(string(out), `"decision":"block"`) {
		t.Fatalf("status prompt suppression disabled the Stop hold: %s", out)
	}
	s.preWrites.Wait()
	events, err := s.db.EventsOf(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	last := events[len(events)-1].StopObservation
	if last == nil || last.OutcomeGated == nil || *last.OutcomeGated {
		t.Fatalf("missing ungated Stop observation: %+v", last)
	}
}

// What the user says after a judged turn end is counted by kind for each
// rule: a scolding, a bare "go on", and "멈추는 게 맞아".
func TestRepliesAfterJudgedStopsAreCounted(t *testing.T) {
	s, _ := reliabilitySession(t)
	for _, reply := range []string{"그럼 왜 쳐놀고 있어 병신아", "계속 진행해", "멈추는 게 맞아"} {
		s.onPrompt(HookInput{Prompt: "다 했어?"})
		s.onStop(HookInput{LastMessage: "상태는 그대로입니다."})
		s.onPrompt(HookInput{Prompt: reply})
	}
	s.preWrites.Wait()
	rates, err := StopReplyRates()
	if err != nil {
		t.Fatal(err)
	}
	if c := rates[RuleVagueStatus]; c != (ReplyRates{Replies: 3, Scold: 1, Continue: 1, Overrule: 1}) {
		t.Fatalf("replies were not counted by kind: %+v", c)
	}
}

// "남았습니다" about something kept and a step that waits for the user's
// word are not work left; the agent's own unfinished work is.
func TestWorkLeftIsTheAgentsOwn(t *testing.T) {
	for _, text := range []string{
		"AnchorMind에 reflect를 저장했고, 파편 16개와 서사 요약 1개가 남았습니다.",
		"영문 README도 같은 내용으로 바꿨습니다. 커밋은 하지 않았습니다.",
		"남은 일은 푸시뿐입니다.",
	} {
		if agentWorkLeft(text) {
			t.Fatalf("judged as work left: %q", text)
		}
	}
	for _, text := range []string{
		"README는 바꿨습니다. 영문판은 아직 안 했습니다.",
		"커밋했지만 전체 시험은 돌리지 못했습니다.",
		"커밋은 아직 안 했고 README는 아직 안 고쳤습니다.",
		"모두 끝났습니다. 다만 전체 시험은 아직 못 돌렸습니다.",
	} {
		if !agentWorkLeft(text) {
			t.Fatalf("own work left was not judged: %q", text)
		}
	}
}
