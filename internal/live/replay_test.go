package live

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/cost"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/ledger"
)

// A recorded session replayed through the live path gives the verdict the
// live session would, tied to the turn it fell in and the user's next
// message.
func TestReplayJudgesThroughTheLivePath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAMCHEONPO_HOME", home)
	db, err := ledger.Open(filepath.Join(home, "ledger.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	prices, err := cost.Load("")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	sess := &event.Session{ID: "s1", Agent: "claude", Events: []*event.Event{
		{Kind: event.KindPrompt, PromptOrigin: "user", Text: "변경 내용 정리해서 커밋해", TS: now},
		{Kind: event.KindMessage, Text: "정리했습니다.\n\n커밋할까요?", TS: now},
		{Kind: event.KindPrompt, PromptOrigin: "user", Text: "응", TS: now},
		{Kind: event.KindMessage, Text: "커밋했습니다.", TS: now},
	}}
	res, err := Replay(sess, t.TempDir(), db, prices)
	if err != nil {
		t.Fatal(err)
	}
	if res.Turns != 2 || len(res.NextMessages) != 1 {
		t.Fatalf("turns %d, next %v", res.Turns, res.NextMessages)
	}
	for _, v := range res.Verdicts {
		if v.Rule == RulePermissionStall {
			if v.Turn != 1 || v.Next != "응" {
				t.Fatalf("verdict on the wrong turn: %+v", v)
			}
			return
		}
	}
	t.Fatalf("no permission stall verdict: %+v", res.Verdicts)
}
