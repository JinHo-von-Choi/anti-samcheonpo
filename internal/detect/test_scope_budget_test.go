package detect

import (
	"testing"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/contract"
)

func TestBuriedRemainder(t *testing.T) {
	if !buriedRemainder([]string{"CLI에 영어를 붙였습니다.", "남은 제한은 다음과 같습니다."}) {
		t.Error("a finished opening with remaining work later is the pattern")
	}
	if buriedRemainder([]string{"아직 전부 끝나지 않았습니다.", "남은 작업은 다음과 같습니다."}) {
		t.Error("an opening that says it is not done is the wanted form")
	}
}

func TestAcceptedSuiteUsesNewInputsAfterTheBudget(t *testing.T) {
	const suite = "go test ./..."
	b := newB(t, "계약대로 구현해 줘", &contract.Contract{Done: []contract.Check{{ID: "all", Check: suite, Pure: true}}})
	b.e.Cfg.Detectors.S1.FullChecksPerRequest = 1
	b.run(suite, 0, "ok", time.Second)
	assertBudget := func(cmd string, blocked bool) {
		t.Helper()
		ev := withExecFP(shellRun(cmd, 0, "", 0))
		ev.Seq, ev.WSBefore = b.seq, b.ws
		sig := b.e.FullBudgetPre(ev)
		if (sig != nil && sig.Rule == RuleFullBudget) != blocked {
			t.Fatalf("budget blocked %q: %v, verdict %+v", cmd, blocked, sig)
		}
	}
	assertBudget(suite, true)
	b.write("README.md", "docs", []string{"new docs"}, nil)
	assertBudget(suite, true)
	b.write("app.go", "code", []string{"package app"}, nil)
	assertBudget("go test -race ./...", true)
	assertBudget("cd sub && go test ./...", true)
	assertBudget(suite, false)
	if sig := b.pre(suite); sig != nil {
		t.Fatalf("changed inputs blocked by the pre-tool guard: %+v", sig)
	}
	b.run(suite, 0, "ok", time.Second)
	assertBudget(suite, true)
	b.e.Accepted = false
	b.write("app.go", "other", []string{"package main"}, nil)
	assertBudget(suite, true)
}

func TestAcceptedSuiteReservesInputUntilCancellation(t *testing.T) {
	b := newB(t, "implement", &contract.Contract{Done: []contract.Check{{ID: "all", Check: "go test ./...", Pure: true}}})
	b.e.Mode = "live"
	b.e.Cfg.Detectors.S1.FullChecksPerRequest = 1
	for i, cmd := range []string{"go test -race ./...", "go test ./...", "go test ./..."} {
		ev := withExecFP(shellRun(cmd, 0, "", 0))
		ev.CallID, ev.WSBefore, ev.Seq = string(rune('a'+i)), "same", int64(i+1)
		got := b.e.FullBudgetPre(ev)
		if i == 2 {
			if got == nil || got.Rule != RuleFullBudget {
				t.Fatalf("parallel duplicate verdict: %+v", got)
			}
			b.e.ForgetAllowed("b")
			if got := b.e.FullBudgetPre(ev); got != nil {
				t.Fatalf("cancelled call still reserves the check: %+v", got)
			}
		} else {
			if got != nil {
				t.Fatalf("eligible check was blocked: %+v", got)
			}
			b.e.NoteAllowed(ev)
		}
	}
}

func TestFullRequestWording(t *testing.T) {
	for text, want := range map[string]bool{"전체 시험 돌려": true, "run the full tests": true, "전체 시험 돌리지 마": false, "don't run the full test suite": false, "버튼 고쳐": false} {
		if got := fullRequestRe.MatchString(text) && !fullRequestNotRe.MatchString(text); got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
}
