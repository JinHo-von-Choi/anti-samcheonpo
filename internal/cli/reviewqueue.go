package cli

import (
	"encoding/json"
	"fmt"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/classify"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/detect"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/eval"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/fp"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/lang"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/ledger"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/rulepack"
	"github.com/spf13/cobra"
	"os"
	"path/filepath"
	"sort"
	"time"
)

type ReviewItem = eval.ReviewItem
type ReviewQueue = eval.ReviewQueue

func reviewQueueCmd() *cobra.Command {
	var out, since, rule, agent string
	var candidates, controls int
	var requireNative bool
	c := &cobra.Command{Use: "prepare-review", Short: lang.T("실제 원장에서 독립 사람 검토 큐를 고정 (정답 라벨 생성 없음)"), Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		if out == "" || candidates < 1 || controls < 1 || candidates > 10000 || controls > 10000 {
			return fmt.Errorf("%s", lang.T("--out과 1~10000 범위의 표본 목표가 필요합니다"))
		}
		if rule != "" && !eval.SupportsRuleReview(rule) {
			return fmt.Errorf(lang.T("규칙별 검토를 지원하지 않는 규칙: %s"), rule)
		}
		from, err := ParseSince(since, time.Now())
		if err != nil {
			return err
		}
		db, err := ledger.OpenReadOnly(dbPath())
		if err != nil {
			return err
		}
		defer db.Close()
		queue, err := prepareReviewQueue(db, from, candidates, controls, requireNative, agent, rule)
		if err != nil {
			return err
		}
		if err = os.MkdirAll(out, 0700); err != nil {
			return err
		}
		raw, err := json.MarshalIndent(queue, "", "  ")
		if err != nil {
			return err
		}
		if err = writeAtomicMode(filepath.Join(out, "review-queue.json"), append(raw, '\n'), 0600); err != nil {
			return err
		}
		if queue.TargetRule != "" {
			type blindItem struct {
				Session string `json:"session"`
				Agent   string `json:"agent"`
				Start   int64  `json:"start"`
				End     int64  `json:"end"`
			}
			items := make([]blindItem, 0, len(queue.Items))
			for _, item := range queue.Items {
				items = append(items, blindItem{item.Session, item.Agent, item.Start, item.End})
			}
			reviewer, err := json.MarshalIndent(map[string]any{
				"target_rule": queue.TargetRule, "queue_digest": queue.Digest, "items": items,
			}, "", "  ")
			if err != nil {
				return err
			}
			if err := writeAtomicMode(filepath.Join(out, "reviewer-queue.json"), append(reviewer, '\n'), 0600); err != nil {
				return err
			}
		}
		// A public summary excludes raw session ids and paths.
		summary := map[string]any{"version": queue.Version, "queue_digest": queue.Digest, "candidate_intervals": queue.Candidates, "unreviewed_control_intervals": queue.Controls, "platforms": queue.Platforms, "labels_created": false, "promotion_eligible": false, "limitations": queue.Limitation}
		if queue.TargetRule != "" {
			summary["target_rule"], summary["population"] = queue.TargetRule, queue.Population
			if queue.TargetRule == "s1.full_suite_budget" {
				summary["control_opportunity"] = "recorded_full_suite_command"
			} else {
				summary["control_opportunity"] = "observed_stop_after_user_request"
			}
		}
		nativeCount := 0
		for _, item := range queue.Items {
			if item.NativeSourceSHA256 != "" {
				nativeCount++
			}
		}
		summary["native_sources_available"], summary["native_source_required"] = nativeCount, requireNative
		raw, err = json.MarshalIndent(summary, "", "  ")
		if err != nil {
			return err
		}
		if err = writeAtomicMode(filepath.Join(out, "summary.json"), append(raw, '\n'), 0600); err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), lang.T("사람 검토 큐: 후보 %d/%d · 미검토 대조 %d/%d · 플랫폼 %d종\n정답 라벨 0건 · 승격 불가 · 별도 두 사람 독립 검토 필요\n"), queue.Candidates, candidates, queue.Controls, controls, len(queue.Platforms))
		return nil
	}}
	c.Flags().StringVar(&out, "out", "", lang.T("접근 제한 검토 자료 폴더"))
	c.Flags().StringVar(&since, "since", "30d", lang.T("자료 조회 기간"))
	c.Flags().IntVar(&candidates, "candidate-target", 200, lang.T("의심/실패 후보 목표; 정답 양성 수가 아님"))
	c.Flags().IntVar(&controls, "control-target", 400, lang.T("정상 여부를 사람이 검토할 대조 구간 목표"))
	c.Flags().StringVar(&rule, "rule", "", lang.T("검토할 규칙 (생략하면 일반 증상 검토)"))
	c.Flags().StringVar(&agent, "agent", "all", lang.T("표집할 에이전트"))
	c.Flags().BoolVar(&requireNative, "require-native-source", false, lang.T("해시를 고정할 수 있는 실제 원본이 있는 구간만 선택"))
	return c
}
func prepareQueue(db *ledger.DB, from time.Time, candidateTarget, controlTarget int, nativeRequired ...bool) (ReviewQueue, error) {
	return prepareReviewQueue(db, from, candidateTarget, controlTarget, len(nativeRequired) > 0 && nativeRequired[0], "all", "")
}

func prepareReviewQueue(db *ledger.DB, from time.Time, candidateTarget, controlTarget int, nativeRequired bool, agent, rule string) (ReviewQueue, error) {
	q := ReviewQueue{Version: "review-queue/2", CreatedAt: time.Now().UTC(), RequestedCandidates: candidateTarget, RequestedControls: controlTarget, Platforms: map[string]int{}, Items: []ReviewItem{}, Limitation: lang.T("후보와 대조를 추출한 미검토 자료. 탐지 없음은 정상 라벨이 아니다. 두 사람의 독립 라벨·불일치 조정·저장소/실패 계열 격리·원본 변형 중복 확인 전 precision/recall과 승격은 미확인. 구조화 근거만으로 의미를 판단할 수 없는 구간은 unsure로 남긴다.")}
	q.NativeSourceRequired = nativeRequired
	if rule != "" {
		q.Version, q.TargetRule = "review-queue/3", rule
		q.Population = &eval.ReviewPopulation{Complete: true}
	}
	rows, err := db.Sessions(from, agent, "")
	if err != nil {
		return q, err
	}
	sort.Slice(rows, func(i, j int) bool { return rulepack.Digest(rows[i].ID) < rulepack.Digest(rows[j].ID) })
	var targeted map[string]bool
	if rule != "" {
		targeted, err = ruleCandidateSessions(db, from, agent, rule)
		if err != nil {
			return q, err
		}
	}
	seen := map[string]bool{}
	seenNative := map[string]bool{}
	type sourceStamp struct {
		size     int64
		modified time.Time
		digest   string
	}
	sourceCache := map[string]sourceStamp{}
	for _, row := range rows {
		if q.Candidates >= candidateTarget && q.Controls >= controlTarget {
			if q.Population != nil {
				q.Population.Complete = false
			}
			break
		}
		if q.Population != nil {
			q.Population.Sessions++
			if targeted[row.ID] && q.Candidates >= candidateTarget || !targeted[row.ID] && q.Controls >= controlTarget {
				q.Population.Complete = false
				continue
			}
		}
		// Freeze only stable closed or audit sources.
		var state, evaluator string
		if err := db.QueryRow(`SELECT COALESCE(o.close_reason,''),COALESCE(NULLIF(o.evaluator_version,''),json_extract(sl.seal,'$.evaluator'),'unknown')
			FROM session s LEFT JOIN session_observation o ON o.session_id=s.id
			LEFT JOIN session_seal sl ON sl.session_id=s.id WHERE s.id=?`, row.ID).Scan(&state, &evaluator); err != nil {
			return q, err
		}
		if row.Mode != "audit" && (state == "" || state == ledger.ObservationOpen) {
			continue
		}
		events, err := db.EventsOf(row.ID)
		if err != nil {
			return q, err
		}
		if len(events) < 3 {
			continue
		}
		digest := eval.ReviewSourceDigest(events)
		// Audit/live duplicates with the same recorded source hash stay one source.
		var original string
		if err := db.QueryRow(`SELECT COALESCE(source_hash,'') FROM session WHERE id=?`, row.ID).Scan(&original); err != nil {
			return q, err
		}
		key := digest
		if original != "" {
			key = original
		}
		if seen[key] {
			continue
		}
		var vs []detect.Signal
		if rule == "" || targeted[row.ID] {
			vs, err = db.VerdictsOf(row.ID)
			if err != nil {
				return q, err
			}
		}
		strata := "unreviewed_control"
		start, end := events[0].Seq, events[min(len(events)-1, 63)].Seq
		if rule != "" {
			var pastStops map[int64]bool
			if rule != "s1.full_suite_budget" && row.Mode == "live" {
				pastStops, err = recordedStopInterventions(db, row.ID)
				if err != nil {
					return q, err
				}
			}
			start, end, strata = ruleReviewInterval(rule, row.ID, events, vs, pastStops)
			if strata == "" {
				continue
			}
		} else if len(vs) > 0 {
			strata = "candidate"
			start = vs[0].Seq
			end = start
			if len(vs[0].Evidence) > 0 {
				start = vs[0].Evidence[0]
				end = start
				for _, seq := range vs[0].Evidence {
					start = min(start, seq)
					end = max(end, seq)
				}
			}
		}
		if q.Population == nil && (strata == "candidate" && q.Candidates >= candidateTarget || strata == "unreviewed_control" && q.Controls >= controlTarget) {
			continue
		}
		hasStart, hasEnd := false, false
		applied := false
		for _, e := range events {
			hasStart = hasStart || e.Seq == start
			hasEnd = hasEnd || e.Seq == end
			applied = applied || e.ResultObserved && e.Category == event.CatProduce && (rule == "" || e.Seq >= start && e.Seq <= end)
		}
		if !hasStart || !hasEnd {
			continue
		}
		available := false
		nativeDigest := ""
		if row.Source != "" {
			if st, err := os.Stat(row.Source); err == nil && st.Mode().IsRegular() {
				available = true
				if cached, ok := sourceCache[row.Source]; ok && cached.size == st.Size() && cached.modified.Equal(st.ModTime()) {
					nativeDigest = cached.digest
				} else if st.Size() <= 32<<20 {
					if sha, err := eval.NativeSourceDigest(row.Source); err == nil {
						nativeDigest = sha
						sourceCache[row.Source] = sourceStamp{st.Size(), st.ModTime(), sha}
					}
				}
			}
		}
		if q.NativeSourceRequired && nativeDigest == "" {
			continue
		}
		if nativeDigest != "" && seenNative[nativeDigest] {
			continue
		}
		if nativeDigest != "" {
			seenNative[nativeDigest] = true
		}
		seen[key] = true
		if q.Population != nil {
			if strata == "candidate" {
				q.Population.EligibleCandidates++
				if q.Candidates >= candidateTarget {
					continue
				}
			} else {
				q.Population.EligibleControls++
				if q.Controls >= controlTarget {
					continue
				}
			}
		}
		q.Items = append(q.Items, ReviewItem{Session: row.ID, Agent: row.Agent, Start: start, End: end, Stratum: strata, SourceDigest: digest, RepositoryHash: rulepack.Digest(row.Project), NativeSourceAvailable: available, HasAppliedPatch: applied, LabelStatus: "awaiting_two_independent_humans"})
		item := &q.Items[len(q.Items)-1]
		item.NativeSourceSHA256 = nativeDigest
		if q.TargetRule != "" {
			item.RecordedEvaluator = evaluator
			item.RecordedPrediction = "negative"
			if strata == "candidate" {
				item.RecordedPrediction = "positive"
			}
		}
		q.Platforms[row.Agent]++
		if strata == "candidate" {
			q.Candidates++
		} else {
			q.Controls++
		}
	}
	q.Digest = eval.ReviewQueueDigest(q)
	return q, nil
}

// ruleReviewInterval chooses a deterministic target opportunity in one session.
// Its interval begins with the active request and ends at the trigger.
func ruleReviewInterval(rule, session string, events []*event.Event, verdicts []detect.Signal, pastStops map[int64]bool) (start, end int64, stratum string) {
	fired := map[int64]bool{}
	for _, v := range verdicts {
		if v.Rule == rule {
			fired[v.Seq] = true
		}
	}
	var candidates, controls []int64
	requestSeen := false
	for _, ev := range events {
		if reviewUserPrompt(ev) {
			requestSeen = true
		}
		if !requestSeen {
			continue
		}
		opportunity := ev.ObservedStop || ev.Kind == event.KindStop || pastStops[ev.Seq]
		if rule == "s5.vague_status" || rule == "s5.stop_with_work_left" {
			// A historical matching verdict proves a status opportunity at
			// this Stop. Controls require the recorded request category.
			opportunity = opportunity && (fired[ev.Seq] || ev.StopObservation != nil && ev.StopObservation.StatusQuestion)
		}
		if rule == "s1.full_suite_budget" {
			opportunity = ev.Kind == event.KindTool && (fired[ev.Seq] ||
				ev.Category == event.CatVerify && fullSuiteOpportunity(ev))
		}
		if !opportunity {
			continue
		}
		if fired[ev.Seq] {
			candidates = append(candidates, ev.Seq)
		} else {
			controls = append(controls, ev.Seq)
		}
	}
	opportunities, stratum := candidates, "candidate"
	if len(opportunities) == 0 {
		opportunities, stratum = controls, "unreviewed_control"
	}
	if len(opportunities) == 0 {
		return 0, 0, ""
	}
	best := ""
	for _, seq := range opportunities {
		key := fp.Hash(session, rule, fmt.Sprint(seq))
		if best == "" || key < best {
			end, best = seq, key
		}
	}
	start = events[0].Seq
	for _, ev := range events {
		if ev.Seq > end {
			break
		}
		if reviewUserPrompt(ev) {
			start = ev.Seq
		}
	}
	return start, end, stratum
}

var storedFullSuites = func() map[string]bool {
	known := make(map[string]bool)
	for _, cmd := range []string{"go test ./...", "go test -race ./...", "go test -count=1 ./...", "pytest", "pytest -q", "npm test", "cargo test", "cargo test --workspace"} {
		norm, _ := fp.NormalizeCmd(cmd)
		known[fp.CmdFP(norm)] = true
	}
	return known
}()

func fullSuiteOpportunity(ev *event.Event) bool {
	if ev.CmdNorm != "" {
		return classify.VerifyScope(ev.CmdNorm) == classify.ScopeFull
	}
	return storedFullSuites[ev.CmdFP]
}

func reviewUserPrompt(ev *event.Event) bool {
	return ev.Kind == event.KindPrompt && ev.PromptOrigin != "agent" && ev.PromptOrigin != "harness" && ev.PromptOrigin != "tool"
}

// Identify candidate sessions with the existing session/rule index before
// loading any event contexts.
func ruleCandidateSessions(db *ledger.DB, from time.Time, agent, rule string) (map[string]bool, error) {
	query := `SELECT s.id FROM session s WHERE (s.started_at IS NULL OR s.started_at>=?)
		AND EXISTS (SELECT 1 FROM verdict v WHERE v.session_id=s.id AND v.rule=?)`
	args := []any{from.UTC().Format(time.RFC3339Nano), rule}
	if agent != "" && agent != "all" {
		query += " AND s.agent=?"
		args = append(args, agent)
	}
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	matches := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		matches[id] = true
	}
	return matches, rows.Err()
}

// Older ledgers can establish a Stop boundary from an intervention routed
// at Stop. A generic assistant message cannot establish that boundary.
func recordedStopInterventions(db *ledger.DB, id string) (map[int64]bool, error) {
	rows, err := db.Query(`SELECT DISTINCT seq FROM intervention WHERE session_id=? AND
		CASE WHEN json_valid(metadata) THEN json_extract(metadata,'$.phase') END = 'stop'`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	stops := map[int64]bool{}
	for rows.Next() {
		var seq int64
		if err := rows.Scan(&seq); err != nil {
			return nil, err
		}
		stops[seq] = true
	}
	return stops, rows.Err()
}
