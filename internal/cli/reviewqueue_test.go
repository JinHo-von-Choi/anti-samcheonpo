package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/analyze"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/config"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/cost"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/detect"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/eval"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/fp"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/sources"
)

func TestPrepareReviewRequiresNativeSource(t *testing.T) {
	t.Setenv("SAMCHEONPO_HOME", t.TempDir())
	raw, err := os.ReadFile("../../conformance/cases/claude-behavior-alias-loop/input.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "source.jsonl")
	if err = os.WriteFile(source, raw, 0600); err != nil {
		t.Fatal(err)
	}
	s, err := sources.Parse(sources.File{Path: source, Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	s.Mode = "audit"
	prices, _ := cost.Load("")
	r, err := analyze.Run(s, analyze.Options{Config: config.Default(), Prices: prices})
	if err != nil {
		t.Fatal(err)
	}
	db, err := openDB()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.SaveAnalysis(r, 0, 0, nil); err != nil {
		t.Fatal(err)
	}
	q, err := prepareQueue(db, time.Time{}, 1, 1, true)
	if err != nil || len(q.Items) != 1 || q.Items[0].NativeSourceSHA256 == "" || q.LabelsCreated {
		t.Fatalf("native queue: %+v %v", q, err)
	}
	if err = os.Remove(source); err != nil {
		t.Fatal(err)
	}
	q, err = prepareQueue(db, time.Time{}, 1, 1, true)
	if err != nil || len(q.Items) != 0 {
		t.Fatalf("missing source selected: %+v %v", q, err)
	}
	q, err = prepareQueue(db, time.Time{}, 1, 1)
	if err != nil || len(q.Items) != 1 || q.Items[0].NativeSourceAvailable {
		t.Fatalf("legacy observation queue changed: %+v %v", q, err)
	}
}

func TestRuleReviewQueueAndLabelCLI(t *testing.T) {
	t.Setenv("SAMCHEONPO_HOME", t.TempDir())
	db, err := openDB()
	if err != nil {
		t.Fatal(err)
	}
	for _, sid := range []string{"candidate", "control", "progress-only"} {
		if err := db.UpsertLive(sid, "codex", t.TempDir(), "", ""); err != nil {
			t.Fatal(err)
		}
		for seq, kind := range []event.Kind{event.KindPrompt, event.KindTool, event.KindMessage} {
			ev := &event.Event{Seq: int64(seq + 1), Kind: kind, Summary: string(kind), TS: time.Now(), ObservedStop: kind == event.KindMessage && sid != "progress-only"}
			if err := db.InsertLiveEvent(sid, ev); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.Exec("UPDATE session_observation SET close_reason='session_end' WHERE session_id=?", sid); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.InsertLiveVerdict("candidate", detect.Signal{ID: "other", Seq: 2, Rule: "s4.read_only_streak", Level: 1}, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertLiveVerdict("candidate", detect.Signal{ID: "stop", Seq: 3, Rule: "s5.unjustified_stop", Level: 1}, "", ""); err != nil {
		t.Fatal(err)
	}
	db.Close()
	dir := t.TempDir()
	cmd := reviewQueueCmd()
	cmd.SetArgs([]string{"--rule", "s5.unjustified_stop", "--agent", "codex", "--out", dir})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "review-queue.json")
	q, err := eval.LoadReviewQueue(path)
	if err != nil || q.Candidates != 1 || q.Controls != 1 || q.TargetRule != "s5.unjustified_stop" {
		t.Fatalf("%+v %v", q, err)
	}
	blind, err := os.ReadFile(filepath.Join(dir, "reviewer-queue.json"))
	if err != nil || bytes.Contains(blind, []byte("stratum")) {
		t.Fatalf("missing or unblinded file: %s %v", blind, err)
	}
	for _, item := range q.Items {
		if item.Start != 1 || item.End != 3 {
			t.Fatalf("wrong target interval: %+v", item)
		}
	}
	labels := t.TempDir()
	for _, person := range []string{"alice", "bob"} {
		vote := labelCmd()
		vote.SetArgs([]string{"candidate", "--queue", path, "--start", "1", "--end", "3", "--rule-vote", "positive", "--labeler", person, "--dir", labels})
		if err := vote.Execute(); err != nil {
			t.Fatal(err)
		}
	}
	// A later re-analysis can replace the verdict without changing the events.
	db, err = openDB()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DELETE FROM verdict WHERE id='stop'"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE event SET summary='changed source' WHERE session_id='control' AND seq=3"); err != nil {
		t.Fatal(err)
	}
	db.Close()

	refreshed := q
	refreshed.CreatedAt = q.CreatedAt.Add(time.Second)
	refreshed.Digest = eval.ReviewQueueDigest(refreshed)
	raw, err := json.Marshal(refreshed)
	if err != nil {
		t.Fatal(err)
	}
	refreshedPath := filepath.Join(dir, "refreshed.json")
	if err := os.WriteFile(refreshedPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	vote := labelCmd()
	vote.SetArgs([]string{"candidate", "--queue", refreshedPath, "--start", "1", "--end", "3", "--rule-vote", "positive", "--labeler", "alice", "--dir", labels})
	if err := vote.Execute(); err != nil {
		t.Fatal(err)
	}

	var out strings.Builder
	compare := compareCmd()
	compare.SetOut(&out)
	compare.SetArgs([]string{"--queue", path, "--labels", labels})
	if err := compare.Execute(); err != nil {
		t.Fatal(err)
	}
	var summary struct {
		Scores map[string]eval.RuleReviewScore `json:"recorded_scores_by_agent"`
	}
	if err := json.Unmarshal([]byte(out.String()), &summary); err != nil {
		t.Fatal(err)
	}
	if score := summary.Scores["codex"]; score.TP != 1 || score.Unknown != 1 {
		t.Fatalf("%+v", summary)
	}
}

func TestReplayObservedTextStopRequiresMatchingHookText(t *testing.T) {
	t.Setenv("SAMCHEONPO_HOME", t.TempDir())
	db, err := openDB()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.UpsertLive("review", "codex", t.TempDir(), "", ""); err != nil {
		t.Fatal(err)
	}
	const request, answer = "다 했냐?", "상태는 그대로입니다."
	recorded := []*event.Event{
		{Seq: 1, Kind: event.KindPrompt, PromptOrigin: "user"},
		{Seq: 2, Kind: event.KindMessage, ObservedStop: true,
			StopObservation: &event.StopObservation{RequestHash: fp.Hash(request), AnswerHash: fp.Hash(answer), StatusQuestion: true}},
	}
	native := []*event.Event{{Text: request}, {Text: answer}}
	item := eval.ReviewItem{Session: "review", Start: 1, End: 2}
	if prediction, reason := replayObservedTextStop(db, item, "s5.vague_status", recorded, native); prediction != "unknown" || reason != "stop_outcome_gate_not_recorded" {
		t.Fatalf("historical stop: %s %s", prediction, reason)
	}
	gated := true
	recorded[1].StopObservation.OutcomeGated = &gated
	if prediction, reason := replayObservedTextStop(db, item, "s5.vague_status", recorded, native); prediction != "negative" {
		t.Fatalf("gated stop: %s %s", prediction, reason)
	}
	gated = false
	if prediction, reason := replayObservedTextStop(db, item, "s5.vague_status", recorded, native); prediction != "positive" {
		t.Fatalf("verified stop: %s %s", prediction, reason)
	}
	native[1].Text = "아직 안 끝났습니다."
	if prediction, reason := replayObservedTextStop(db, item, "s5.vague_status", recorded, native); prediction != "unknown" || reason != "stop_text_not_verified" {
		t.Fatalf("unverified stop: %s %s", prediction, reason)
	}
}
