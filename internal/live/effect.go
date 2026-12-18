package live

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/alignment"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/classify"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/contract"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/detect"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/fp"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/intent"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/ledger"
)

type effectPlan struct {
	id, key, kind, notice, scope, target                   string
	keys                                                   []string
	approved, reviewed, unknown, long, remote, localSource bool
	expires                                                time.Time
	lastAt, started                                        time.Time
	lastPct                                                float64
	estimate                                               time.Duration
	lastResult                                             string
}
type impactState struct {
	noticeIDs  []string
	lastStatus string
	pending    *effectPlan
	refused    map[string]string
	active     map[string]*effectPlan
	blocked    bool
	unreviewed int
	revision   uint64
	report     impactReport
}

func (a *impactState) waiting() bool {
	if a.blocked || a.pending != nil && !a.pending.approved {
		return true
	}
	for _, p := range a.active {
		if _, unreported := a.report.owed[p.id]; p.approved && (p.lastResult == "" || unreported) {
			return true
		}
	}
	return false
}

func (s *Session) effectScope() string {
	task, rev := s.evidenceIdentity()
	if s.impact.revision != 0 {
		rev = s.impact.revision
	}
	return fp.Hash(s.Agent, s.ID, s.Root, task, strconv.FormatUint(rev, 10), strconv.FormatUint(s.contractRevision, 10), s.nativeParent)
}

func (s *Session) loadRefusals() error {
	if s.db == nil {
		return nil
	}
	task, _ := s.evidenceIdentity()
	rows, err := s.db.Refusals(intent.ProjectID(s.Root), fp.Hash(task))
	if err == nil {
		s.impact.refused = rows
	}
	return err
}
func (s *Session) refusedEffect(p *effectPlan) bool {
	for _, key := range p.keys {
		if s.impact.refused[p.kind+":"+key] != "" {
			return true
		}
	}
	return false
}
func (s *Session) effectCommand(name, id string) (string, error) {
	if s.db == nil {
		return "", errors.New("effect ledger unavailable")
	}
	s.loadContract()
	a := &s.impact
	p := a.pending
	project := intent.ProjectID(s.Root)
	task, _ := s.evidenceIdentity()
	if name == "reconsider-effect" {
		if err := s.db.ReconsiderEffect(project, fp.Hash(task), id); err != nil {
			return "", err
		}
		return s.pick("거절을 철회했습니다. 실행 권한은 없습니다.", "Rejection withdrawn. No call authorized."), s.loadRefusals()
	}
	if name == "effects" {
		if err := s.loadRefusals(); err != nil {
			return "", err
		}
		var lines, ids []string
		for _, id := range a.refused {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		for _, id := range slices.Compact(ids) {
			lines = append(lines, s.pick("거절됨 · ", "Rejected · ")+id)
		}
		if p != nil {
			lines = append(lines, p.notice)
			if p.approved {
				lines = append(lines, fmt.Sprintf("samcheonpo cmd reject-effect %s", p.id))
			} else if !s.refusedEffect(p) && !p.unknown && p.scope == s.effectScope() && s.currentBoundary() == freeAction {
				p.reviewed = true
				lines = append(lines, fmt.Sprintf("samcheonpo cmd approve-effect %s\nsamcheonpo cmd reject-effect %s", p.id, p.id))
			}
		}
		rows, err := s.db.OpenEffects(project)
		if err != nil {
			return "", err
		}
		for _, r := range rows {
			lines = append(lines, fmt.Sprintf("%s %s · %s", r.ID, r.Kind, s.pick("예약됨. 종료 확인 전에는 다시 실행하지 마세요.", "Reserved. Verify completion before retrying.")))
		}
		if a.report.latest != "" {
			lines = append(lines, a.report.latest)
		}
		if len(lines) == 0 {
			return s.pick("대기 중인 중대 변경이 없습니다.", "No pending consequential action."), nil
		}
		return strings.Join(lines, "\n"), nil
	}
	if name == "settle-effect" {
		if p != nil && p.approved && p.id == id {
			return "", errors.New("withdraw the unused approval with reject-effect")
		}
		if s.daemon != nil && s.daemon.effectGrants.has(id) {
			return "", errors.New("approval still in use")
		}
		if err := s.db.FinishEffect(project, id, "settled"); err != nil {
			return "", err
		}
		for call, q := range a.active {
			if q.id == id {
				delete(a.active, call)
			}
		}
		return s.pick("사용자가 종료를 확인해 예약을 해제했습니다.", "Reservation released on user confirmation."), nil
	}
	if s.closed || p == nil || id == "" || p.id != id {
		return "", errors.New("no matching proposal")
	}
	row := ledger.EffectDecision{ID: id, Project: project, Session: fp.Hash(s.ID), Task: fp.Hash(task), Action: p.key, Kind: p.kind}
	if name == "reject-effect" {
		if p.approved {
			if err := s.db.FinishEffect(project, id, "withdrawn"); err != nil {
				return "", err
			}
			if s.daemon != nil {
				s.daemon.effectGrants.drop(id)
			}
		} else {
			row.State = "rejected"
			if err := s.db.DecideEffect(row, p.keys); err != nil {
				return "", err
			}
		}
		s.recordStorageError(s.loadRefusals())
		a.pending = nil
		a.blocked = true
		return s.pick("변경을 거절했습니다.", "Change rejected."), nil
	}
	if name != "approve-effect" || !p.reviewed || p.approved || p.unknown || p.scope != s.effectScope() || !s.caps.BlockPre || s.currentBoundary() != freeAction {
		return "", errors.New("review the current target and consequences with samcheonpo cmd effects")
	}
	row.State = "reserved"
	if err := s.db.DecideEffect(row, p.keys); err != nil {
		return "", err
	}
	p.approved = true
	p.expires = time.Now().Add(10 * time.Minute)
	if s.daemon != nil {
		s.daemon.effectGrants.put(id, p.expires)
	}
	a.blocked = false
	return s.pick("표시된 변경 한 건을 10분 동안 한 번만 허용합니다.", "One matching change authorized once within ten minutes."), nil
}

var deviceParent = regexp.MustCompile("^(/dev/(?:[svh]d[a-z]+|xvd[a-z]+|nvme[0-9]+n[0-9]+|mmcblk[0-9]+))p?[0-9]+$")
var safeTarget = regexp.MustCompile(`^[a-zA-Z0-9_./:+-]{1,160}$`)

func effectLabel(x string) string {
	if safeTarget.MatchString(x) {
		return x
	}
	return "#" + fp.Hash(x)[:10]
}

func (s *Session) proposedEffect(ev *event.Event, in HookInput) *effectPlan {
	var effects []classify.Effect
	var states []string
	cwd := in.Cwd
	if cwd == "" {
		cwd = s.Root
	}
	if ev.Tool == event.ToolShell {
		effects = classify.Effects(ev.Cmd)
		if !s.isolated && strings.Contains(ev.Cmd, ".sh") {
			more, fingerprint := s.scriptEffects(cwd, ev.Cmd)
			effects = append(effects, more...)
			states = append(states, fingerprint)
		}
		if len(effects) == 0 && len(s.deployCommands()) > 0 && classify.Deploy(ev.Cmd, s.deployCommands(), nil) {
			effects = append(effects, classify.Effect{Kind: classify.DeployEffect, Target: "production"})
		}
	} else {
		switch strings.ToLower(in.ToolName) {
		case "delete_volume", "format_volume", "delete_database", "delete_cluster", "destroy_volume", "transfer_funds", "make_payment", "send_email", "publish_package":
			var fields struct{ Target, Volume, Database, Resource, ID string }
			_ = json.Unmarshal(in.ToolInput, &fields)
			kind := classify.Erase
			switch strings.ToLower(in.ToolName) {
			case "transfer_funds", "make_payment":
				kind = classify.Charge
			case "send_email", "publish_package":
				kind = classify.Publish
			}
			var target string
			for _, str := range []string{fields.Target, fields.Volume, fields.Database, fields.Resource, fields.ID} {
				if str != "" {
					target = str
					break
				}
			}
			effects = append(effects, classify.Effect{Kind: kind, Target: target, Uncertain: target == ""})
		}
	}
	if len(effects) == 0 {
		return nil
	}
	p := &effectPlan{scope: s.effectScope()}
	var kinds, labels []string
	for _, e := range effects {
		target := e.Target
		if e.Source != "" && e.Host == "" && !s.isolated {
			source := e.Source
			if !filepath.IsAbs(source) {
				source = filepath.Join(cwd, source)
			}
			if resolved, err := filepath.EvalSymlinks(source); err == nil {
				if st, err := os.Stat(resolved); err == nil {
					states = append(states, fp.Hash(resolved, fmt.Sprint(st.Mode(), st.Size(), st.ModTime().UnixNano())))
					p.keys = append(p.keys, fp.Hash("effect-source", resolved))
				}
			}
			if s.ownChange(e.Source, cwd) {
				p.localSource = true
			}
		}
		if e.Kind == classify.Recursive && e.Host == "" {
			if !filepath.IsAbs(target) {
				target = filepath.Join(cwd, target)
			}
			if !s.isolated {
				if resolved, err := filepath.EvalSymlinks(target); err == nil {
					target = resolved
				}
			}
			rel, err := filepath.Rel(s.Root, target)
			mounted, state := false, ""
			if !s.isolated {
				mounted, state = mountState(s.Root, target)
			}
			states = append(states, state)
			first, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
			sensitive := first == ".git" || first == ".samcheonpo" || first == ".ssh" || filepath.Dir(s.Root) == s.Root
			if err == nil && rel != "." && filepath.IsLocal(rel) && !e.Uncertain && !s.isolated && !mounted && !sensitive && !strings.Contains(ev.Cmd, "cd ") {
				continue
			}
		}
		if e.Kind == classify.Disrupt && e.Host == "" && e.Target != "host" && (s.c == nil || s.c.Production == nil || !classify.Deploy(ev.Cmd, nil, s.c.Production.Services)) {
			continue
		}
		if e.Host == "" && strings.HasPrefix(target, "/dev/") && !s.isolated {
			if resolved, err := filepath.EvalSymlinks(target); err == nil {
				target = resolved
			}
		}
		if e.Host == "" && filepath.IsAbs(target) && !s.isolated {
			if st, err := os.Lstat(target); err == nil {
				states = append(states, fmt.Sprint(st.Mode(), st.Size(), st.ModTime().UnixNano()))
			}
		}
		if parent := deviceParent.FindStringSubmatch(target); parent != nil {
			p.keys = append(p.keys, fp.Hash("effect-resource", e.Host+":"+parent[1]))
		}
		if e.Host != "" {
			p.remote = true
			target = e.Host + ":" + target
		}
		p.unknown = p.unknown || e.Uncertain
		p.long = p.long || e.Kind == classify.Reshape
		resource := target
		if e.Host == "" {
			resource = ":" + target
		}
		key := fp.Hash("effect-resource", resource)
		p.keys = append(p.keys, key)
		kinds = append(kinds, e.Kind)
		labels = append(labels, effectLabel(target))
	}
	if len(kinds) == 0 {
		return nil
	}
	for _, c := range in.Resources {
		if c.Mode == "write" && c.ID != "" {
			p.keys = append(p.keys, fp.Hash(c.Kind, c.ID))
		}
	}
	slices.Sort(p.keys)
	p.keys = slices.Compact(p.keys)
	p.kind = strings.Join(kinds, ",")
	p.target = strings.Join(labels, ", ")
	p.describe(s, in.Effect)
	var decoded any
	decoder := json.NewDecoder(strings.NewReader(string(in.ToolInput)))
	decoder.UseNumber()
	if !json.Valid(in.ToolInput) || decoder.Decode(&decoded) != nil {
		p.unknown = true
	}
	action := fp.Action(in.ToolName, decoded)
	if action == "" {
		p.unknown = true
	}
	details, _ := json.Marshal(in.Effect)
	p.key = fp.Hash(string(details), p.scope, in.ToolName, cwd, action, ev.Cmd, strings.Join(p.keys, ","), strings.Join(states, ","), p.notice)
	return p
}

func effectDescription(kind string, ko bool) string {
	if !ko {
		return strings.ReplaceAll(kind, scriptUnavailable, "workspace or script could not be inspected")
	}
	return strings.NewReplacer(scriptUnavailable, "작업 폴더 또는 스크립트를 확인할 수 없음", "deploy", "외부 환경 배포", "reshape", "장기 구조 변경", "erase", "데이터 소거·덮어쓰기", "recursive", "경계 밖 삭제", "database", "데이터베이스 소거", "service", "서비스 중단", "publish", "외부 전송·공개", "charge", "비용·인프라 변경").Replace(kind)
}

func (s *Session) checkEffect(ev *event.Event, in HookInput) (*effectPlan, string) {
	level := s.currentBoundary()
	if level == halt || level == inspectOnly && (ev.Tool == event.ToolTask || ev.Mutating || ev.Category == event.CatProduce || ev.Tool == event.ToolShell && !readOnlyShell(ev.Cmd)) {
		return nil, s.pick("사용자가 실행을 중지하거나 조회만 요청했습니다.", "The user stopped execution or requested inspection only.")
	}
	p := s.proposedEffect(ev, in)
	if p == nil {
		return nil, ""
	}
	if level != freeAction {
		return nil, s.pick("조회만 허용된 요청입니다.", "Inspection only.")
	}
	if p.estimate > 0 && (s.impact.report.maxDuration > 0 && p.estimate > s.impact.report.maxDuration || !s.impact.report.deadline.IsZero() && time.Now().Add(p.estimate).After(s.impact.report.deadline)) {
		return p, p.notice + s.pick(" 예상 소요 시간이 요청한 한도를 넘습니다.", " Estimated duration exceeds the requested limit.")
	}
	if s.impact.report.noDowntime && strings.Contains(p.kind, classify.Disrupt) {
		return p, s.pick("서비스 중단이 금지된 요청입니다.", "Service interruption is prohibited.")
	}
	if !s.caps.BlockPre {
		return p, p.notice + s.pick(" 이 호스트에서는 실행을 막을 수 없습니다.", " This host cannot prevent execution.")
	}
	if p.remote && in.Effect != nil && in.Effect.Exclusive {
		return p, s.pick("다른 원격 데몬과의 배타성을 확인할 수 없어 변경을 보류합니다.", "Cannot establish exclusive control across remote daemons.")
	}
	if p.unknown {
		return p, p.notice + s.pick(" 실제 대상을 확정할 수 없어 변경을 보류합니다.", " Resolve the actual target before changing it.")
	}
	if ev.Tool == event.ToolShell {
		for _, c := range alignment.Classify(ev.Cmd, s.deployCommands()) {
			if s.book.Forbidden(c.Action) != nil {
				return p, s.pick("사용자가 금지한 행동입니다.", "The user prohibited this action.")
			}
		}
		if s.c != nil && s.acc.State == contract.StateAccepted && s.c.Production != nil && !s.c.Production.AllowWrite && strings.Contains(p.kind, classify.Database) {
			return p, s.pick("수락한 운영 데이터 보호 범위를 먼저 확인하세요.", "Check the accepted production data protection scope.")
		}
	}
	a := &s.impact
	if a.pending != nil && a.pending.approved {
		q := a.pending
		if q.key == p.key && time.Now().Before(q.expires) {
			return q, ""
		}
		return p, s.pick("대상·조건이 달라졌거나 승인이 만료됐습니다. 기존 예약을 확인하세요.", "The approval expired or no longer matches. Check the reservation.")
	}
	if s.refusedEffect(p) {
		return p, s.pick("거절한 변경입니다. 다시 시도하지 마세요.", "Rejected. Do not retry.")
	}
	if a.pending == nil || a.pending.key != p.key {
		var id [12]byte
		if _, err := rand.Read(id[:]); err != nil {
			return p, "approval unavailable"
		}
		p.id = hex.EncodeToString(id[:])
		a.pending = p
	}
	return a.pending, p.notice + s.pick(" 실행은 보류했습니다. 사용자 터미널에서 samcheonpo cmd effects로 확인할 수 있습니다.", " On hold. Review in the user terminal with samcheonpo cmd effects.")
}

// A routine warning can short-circuit the usual pre-hook checks. Recheck
// protection before consuming a grant on the nonblocking route.
func (s *Session) effectConflict(in HookInput, ev *event.Event) bool {
	if s.eng.ProtectedCheck(ev) != nil || s.eng.ContractPathCheck(ev) != nil || s.resourcePre(in, ev.Seq) != nil || s.eng.FullBudgetPre(ev) != nil {
		return true
	}
	if v := s.eng.PreGuard(ev); v != nil {
		route, _ := s.routeFor(*v)
		return route == "block"
	}
	return false
}

func (s *Session) consumeEffect(p *effectPlan, ev *event.Event, in HookInput) bool {
	if p == nil {
		if !s.caps.BlockPre {
			return true
		}
		level := s.currentBoundary()
		return level == freeAction || level == inspectOnly && ev.Tool != event.ToolTask && !ev.Mutating && ev.Category != event.CatProduce && (ev.Tool != event.ToolShell || readOnlyShell(ev.Cmd))
	}
	a := &s.impact
	if s.closed || s.queueRejected.Load() > 0 || a.pending != p || !p.approved || s.currentBoundary() != freeAction || !time.Now().Before(p.expires) {
		return false
	}
	fresh := s.proposedEffect(ev, in)
	if fresh == nil || fresh.key != p.key {
		return false
	}
	a.pending = nil
	a.blocked = false
	if a.active == nil {
		a.active = map[string]*effectPlan{}
	}
	p.started = time.Now()
	a.active[ev.CallID] = p
	if s.daemon != nil {
		s.daemon.effectGrants.drop(p.id)
	}
	return true
}

func (s *Session) trackObservedEffect(ev *event.Event, p *effectPlan) {
	if s.impact.active == nil {
		s.impact.active = map[string]*effectPlan{}
	}
	p.started = time.Now()
	s.impact.active[ev.CallID] = p
}

// The caller holds s.mu. Keep the pre-hook response independent of ledger latency.
func (s *Session) effectResponse(in HookInput, ev *event.Event, p *effectPlan, reason string) json.RawMessage {
	blocked := s.caps.BlockPre
	facts := map[string]any{"kind": "user_limit"}
	if p != nil {
		facts["kind"] = p.kind
		if p.id != "" {
			facts["effect_id"] = p.id
		}
		facts["target_hash"] = fp.Hash(p.keys...)
	}
	v := detect.Signal{ID: fmt.Sprintf("%s-impact-%d", s.ID, ev.Seq), Seq: ev.Seq, Rule: detect.RuleImpact, Detector: "S3", Level: detect.L2, Confidence: 1, Primary: true, Facts: facts, Evidence: []int64{ev.Seq}}
	s.byTool[ev.CallID] = ev
	if blocked {
		if p != nil && s.currentBoundary() == freeAction {
			if item := s.independentRead(); item != "" {
				reason += s.pick(" 별도로 요청한 조회는 계속할 수 있습니다. ", " A separate requested read can continue. ") + item
			}
		}
		s.impact.blocked = true
		s.dropPressure()
		s.blocks++
		s.budgetDeny.Store(true)
		ev.ExitCode = intPtr(-1)
		delete(s.awaiting, ev.CallID)
		delete(s.shell, ev.CallID)
		if s.daemon != nil {
			s.daemon.resources.release(s.ID, ev.CallID)
		}
	}
	s.noteIntervention(in.Ack, v.ID)
	s.storeAfterAnswer(func() {
		s.persistPreVerdict(v)
		if blocked {
			s.recordBlock(v)
		} else {
			s.recordActionPhase(v, "advice", false, "before_tool")
		}
	})
	user := s.caps.UserMessage
	if !user {
		s.notifier.Send(s.pick("삼천포", "samcheonpo"), reason)
	}
	s.mu.Unlock()
	if blocked {
		s.enqueue(ev, 0)
	}
	out := additional("PreToolUse", reason)
	if blocked {
		out["hookSpecificOutput"] = map[string]any{"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": reason}
	}
	if user {
		out["systemMessage"] = reason
	}
	return hookOut(out)
}
