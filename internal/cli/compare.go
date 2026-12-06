package cli

import (
	"errors"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/analyze"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/config"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/cost"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/eval"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/fp"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/lang"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/ledger"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/live"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/rulepack"
	"github.com/spf13/cobra"
	"os"
)

func compareCmd() *cobra.Command {
	var queuePath, labelsDir, format string
	var editThreshold int
	c := &cobra.Command{Use: "compare", Short: lang.T("고정된 실제 검토 구간에 참조 휴리스틱을 비교 (SDK 실행·효과 검증 아님)"), Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		if editThreshold < 2 || editThreshold > 1000 {
			return errors.New("edit threshold must be 2..1000")
		}
		q, err := eval.LoadReviewQueue(queuePath)
		if err != nil {
			return err
		}
		db, err := ledger.OpenReadOnly(dbPath())
		if err != nil {
			return err
		}
		defer db.Close()
		var labels []eval.Label
		if labelsDir != "" {
			labels, err = eval.LoadLabels(labelsDir)
			if err != nil {
				return err
			}
		}
		if q.TargetRule != "" {
			return compareRuleReview(cmd, db, q, labels, format)
		}
		prices, err := cost.Load("")
		if err != nil {
			return err
		}
		cfg := config.Default()
		scratch, err := os.MkdirTemp("", "samcheonpo-current-replay-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(scratch)
		type row struct {
			SessionHash         string                     `json:"session_hash"`
			Consensus           string                     `json:"review_consensus"`
			Reason              string                     `json:"review_reason"`
			Predictions         []eval.ReferencePrediction `json:"references"`
			RecordedFindings    int                        `json:"recorded_findings"`
			ReferenceSource     string                     `json:"reference_source"`
			CurrentReplayRules  map[string]int             `json:"current_replay_rules"`
			CurrentReplayStatus string                     `json:"current_replay_status"`
			PredictionStates    map[string]string          `json:"prediction_states"`
		}
		rows := []row{}
		cases := []eval.ComparisonCase{}
		detectors := []string{"current_rules", "identical_action_result", "per_file_edit_count"}
		for _, item := range q.Items {
			events, err := db.EventsOf(item.Session)
			if err != nil {
				return err
			}
			if eval.ReviewSourceDigest(events) != item.SourceDigest {
				return errors.New("frozen review source changed")
			}
			// Preserve preceding events for reference windows, then count only
			// predictions whose trigger is in the independently reviewed interval.
			referenceEvents, sourceState := nativeReferenceEvents(db, item, events)
			// Later turns cannot change an earlier interval's prediction or
			// observation eligibility. Retain only its preceding context.
			prefix := referenceEvents[:0:0]
			for _, ev := range referenceEvents {
				if ev.Seq <= item.End {
					prefix = append(prefix, ev)
				}
			}
			referenceEvents = prefix
			predictions := eval.ReferencePredictions(referenceEvents, editThreshold)
			for i := range predictions {
				filtered := [][]int64{}
				for _, seqs := range predictions[i].Evidence {
					trigger := seqs[len(seqs)-1]
					if trigger >= item.Start && trigger <= item.End {
						filtered = append(filtered, seqs)
					}
				}
				predictions[i].Evidence = filtered
			}
			vs, err := db.VerdictsOf(item.Session)
			if err != nil {
				return err
			}
			count := 0
			for _, v := range vs {
				if v.Seq >= item.Start && v.Seq <= item.End {
					count++
				}
			}
			consensus, reason := eval.FrozenReviewConsensus(item, q.Digest, labels)
			currentRules := map[string]int{}
			currentStatus := "native_source_unverified"
			states := map[string]string{"current_rules": "unknown"}
			for _, p := range predictions {
				states[p.Detector] = "unknown"
				if sourceState == "native_frozen_bytes_verified" {
					if len(p.Evidence) > 0 {
						states[p.Detector] = "positive"
					} else if p.Unknown == 0 {
						states[p.Detector] = "negative"
					}
				}
			}
			if sourceState == "native_frozen_bytes_verified" {
				var goal string
				for _, e := range referenceEvents {
					if e.Kind == event.KindPrompt && e.PromptOrigin != "tool" && e.Text != "" {
						goal = e.Text
						break
					}
				}
				s := &event.Session{ID: item.Session, Agent: item.Agent, Mode: "audit", FirstPrompt: goal, ProjectPath: scratch, Events: referenceEvents}
				if replay, e := analyze.Run(s, analyze.Options{Config: cfg, Prices: prices}); e == nil && replay.FormatOK {
					currentStatus = "offline_replay_not_delivered"
					for _, v := range replay.Verdicts {
						if v.Seq >= item.Start && v.Seq <= item.End {
							currentRules[v.Rule]++
						}
					}
					states["current_rules"] = "negative"
					for _, e := range referenceEvents {
						if e.Kind == event.KindTool && (!e.ResultObserved || e.Unknown || e.Background) {
							states["current_rules"] = "unknown"
						}
						for _, d := range e.Decisions {
							if d.Code != "shadow" && d.Code != "cooldown" {
								states["current_rules"] = "unknown"
							}
						}
					}
					if len(currentRules) > 0 {
						states["current_rules"] = "positive"
					}
				} else {
					currentStatus = "offline_replay_failed"
				}
			}
			rows = append(rows, row{rulepack.Digest(item.Session), consensus, reason, predictions, count, sourceState, currentRules, currentStatus, states})
			cases = append(cases, eval.ComparisonCase{Consensus: consensus, Reason: reason, Predictions: states})
		}
		report := map[string]any{"version": "reference-comparison/3", "descriptive_scores": eval.ScoreComparison(cases, detectors), "replay_evaluator_version": analyze.EvaluatorVersion, "replay_config_hash": config.Hash(cfg), "replay_price_version": prices.Version, "queue_digest": q.Digest, "review_intervals": len(rows), "label_records": len(labels), "effectiveness_validated": false, "independent_humans_verified": false, "limitations": lang.T("실제 원장의 고정 구간에 대한 정규화 휴리스틱 비교. 외부 SDK는 실행하지 않음. 구형 원장의 원본 호출/결과 지문 부재는 unknown. 원장 후보를 층화 표집했으므로 모집단 정밀도·재현율로 일반화할 수 없음. 지표는 모든 비교기가 판정 가능하고 검토 답변이 합의된 동일 구간에서만 계산하며, 분모가 없으면 null이다. 구간 이전의 미관측·보류 근거도 보수적으로 유보한다. 사람 검토자 신원·독립성 확인 및 실사용 on/off 효과는 별도 인수."), "runs": rows}
		return printJSONOr(cmd.OutOrStdout(), format, report, lang.T("참조 비교 실행됨. 수치·유보 사유는 --format json으로 확인. 실제 효과 검증은 미완료.\n"))
	}}
	c.Flags().StringVar(&queuePath, "queue", "", lang.T("고정된 실제 검토 큐 JSON"))
	c.Flags().StringVar(&labelsDir, "labels", "", lang.T("실제 사람 라벨 폴더; 생략 시 정답 미확인"))
	c.Flags().IntVar(&editThreshold, "edit-threshold", 10, lang.T("작성한 per-file 편집 휴리스틱의 명시 임계값; 공식 SDK 기본값 아님"))
	c.Flags().StringVar(&format, "format", "json", "json | text")
	return c
}

func compareRuleReview(cmd *cobra.Command, db *ledger.DB, q eval.ReviewQueue, labels []eval.Label, format string) error {
	type reviewed struct {
		Session           string `json:"session_hash"`
		Agent             string `json:"agent"`
		Consensus         string `json:"consensus"`
		Reason            string `json:"consensus_reason"`
		Recorded          string `json:"recorded_prediction"`
		RecordedEvaluator string `json:"recorded_evaluator,omitempty"`
		Replay            string `json:"replay_prediction"`
		ReplayReason      string `json:"replay_reason"`
	}
	rows := []reviewed{}
	recorded, replayed := map[string][]eval.RuleReviewCase{}, map[string][]eval.RuleReviewCase{}
	cfg := config.Default()
	prices, err := cost.Load("")
	if err != nil {
		return err
	}
	for _, item := range q.Items {
		if err := cmd.Context().Err(); err != nil {
			return err
		}
		events, err := db.EventsOf(item.Session)
		if err != nil {
			return err
		}
		state, reason := eval.FrozenRuleConsensus(item, q.TargetRule, q.Digest, labels)
		prediction := item.RecordedPrediction
		if prediction == "" {
			prediction = "unknown"
		}
		replay, replayReason := "unknown", "live_hook_context_not_frozen"
		if eval.ReviewSourceDigest(events) != item.SourceDigest {
			state, reason, prediction, replayReason = "unknown", "frozen_review_source_changed", "unknown", "frozen_review_source_changed"
		} else if item.NativeSourceSHA256 != "" {
			native, origin := nativeReferenceEvents(db, item, events)
			if origin == "native_source_changed" || origin == "native_source_unreadable" || origin == "native_source_missing" {
				state, reason, prediction = "unknown", origin, "unknown"
			}
			if origin == "native_frozen_bytes_verified" {
				if q.TargetRule == "s1.full_suite_budget" {
					replay, replayReason = replayAuditBudget(db, item, native, cfg, prices)
				} else {
					replay, replayReason = replayObservedTextStop(db, item, q.TargetRule, events, native)
				}
			}
		}
		rows = append(rows, reviewed{rulepack.Digest(item.Session), item.Agent, state, reason, prediction, item.RecordedEvaluator, replay, replayReason})
		group := item.RepositoryHash
		if group == "" || group == rulepack.Digest("") {
			group = item.SourceDigest
		}
		recorded[item.Agent] = append(recorded[item.Agent], eval.RuleReviewCase{Group: group, Consensus: state, Prediction: prediction})
		replayed[item.Agent] = append(replayed[item.Agent], eval.RuleReviewCase{Group: group, Consensus: state, Prediction: replay})
	}
	scores, replayScores := map[string]eval.RuleReviewScore{}, map[string]eval.RuleReviewScore{}
	for host, cases := range recorded {
		scores[host] = eval.ScoreRuleReview(cases)
		replayScores[host] = eval.ScoreRuleReview(replayed[host])
	}
	return printJSONOr(cmd.OutOrStdout(), format, map[string]any{
		"version": "rule-review-comparison/1", "target_rule": q.TargetRule,
		"queue_digest": q.Digest, "population": q.Population,
		"recorded_scores_by_agent": scores, "replay_scores_by_agent": replayScores, "effectiveness_validated": false,
		"limitations": lang.T("지표는 규칙별 선택 구간에서 계산합니다. 배포 환경 전체 정밀도·재현율이나 개입 효과를 뜻하지 않습니다."),
		"runs":        rows,
	}, lang.T("규칙 검토 비교 결과는 --format json에서 확인합니다.\n"))
}

// An audited, contract-free run with known default settings can be compared
// through the audit entry point. Live Stop and acceptance require more context.
func replayAuditBudget(db *ledger.DB, item eval.ReviewItem, events []*event.Event, cfg config.Config, prices *cost.Table) (string, string) {
	var mode, contractHash, cfgHash string
	if err := db.QueryRow(`SELECT s.mode,COALESCE(s.contract_hash,''),COALESCE(json_extract(sl.seal,'$.config_hash'),'')
		FROM session s LEFT JOIN session_seal sl ON sl.session_id=s.id WHERE s.id=?`, item.Session).Scan(&mode, &contractHash, &cfgHash); err != nil ||
		mode != "audit" || contractHash != "" || cfgHash != config.Hash(cfg) {
		return "unknown", "original_configuration_or_contract_not_frozen"
	}
	var prefix []*event.Event
	var first string
	for _, ev := range events {
		if ev.Seq > item.End {
			break
		}
		if ev.Kind == event.KindTool && (!ev.ResultObserved || ev.Unknown || ev.Background) {
			return "unknown", "prior_tool_result_missing"
		}
		if first == "" && reviewUserPrompt(ev) {
			first = ev.Text
		}
		prefix = append(prefix, ev)
	}
	if first == "" {
		return "unknown", "request_context_missing"
	}
	result, err := analyze.Run(&event.Session{ID: item.Session, Agent: item.Agent, Mode: "audit", FirstPrompt: first, Events: prefix}, analyze.Options{Config: cfg, Prices: prices})
	if err != nil || !result.FormatOK {
		return "unknown", "offline_replay_failed"
	}
	for _, v := range result.Verdicts {
		if v.Seq >= item.Start && v.Seq <= item.End && v.Rule == "s1.full_suite_budget" {
			return "positive", "verified_audit_replay"
		}
	}
	return "negative", "verified_audit_replay"
}

// A tool-free, contract-free Stop can replay text rules from matching native
// text. General Stop replay also needs execution and worktree context.
func replayObservedTextStop(db *ledger.DB, item eval.ReviewItem, rule string, recorded, native []*event.Event) (string, string) {
	var mode, contractHash string
	if err := db.QueryRow(`SELECT mode,COALESCE(contract_hash,'') FROM session WHERE id=?`, item.Session).Scan(&mode, &contractHash); err != nil ||
		mode != "live" || contractHash != "" {
		return "unknown", "original_contract_context_not_frozen"
	}
	var request string
	for i, ev := range recorded {
		if ev.Seq > item.End {
			break
		}
		if ev.Kind == event.KindTool {
			return "unknown", "stop_tool_context_not_frozen"
		}
		if reviewUserPrompt(ev) {
			request = native[i].Text
		}
		if ev.Seq != item.End {
			continue
		}
		observation := ev.StopObservation
		answer := native[i].Text
		if !ev.ObservedStop || observation == nil || request == "" ||
			observation.RequestHash != fp.Hash(request) || observation.AnswerHash != fp.Hash(answer) {
			return "unknown", "stop_text_not_verified"
		}
		if observation.OutcomeGated == nil {
			return "unknown", "stop_outcome_gate_not_recorded"
		}
		fired, known := live.ReplayTextStop(rule, request, answer, *observation.OutcomeGated)
		switch {
		case !known:
			return "unknown", "stop_requires_workspace_or_verification"
		case fired:
			return "positive", "verified_text_stop_replay"
		default:
			return "negative", "verified_text_stop_replay"
		}
	}
	return "unknown", "stop_boundary_missing"
}
