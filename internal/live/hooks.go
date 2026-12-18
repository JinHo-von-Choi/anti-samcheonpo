package live

import (
	"encoding/json"
	"fmt"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/procscan"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/adapter"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/adapter/codex"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/contract"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/detect"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/fp"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/intent"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/intervene"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/lang"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/receipt"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/rules"
)

// HookInput is the common Claude Code hook payload.
// scheduledRunEnd is the end reason of a run that has no next turn.
const scheduledRunEnd = "scheduled_run_end"

type HookInput struct {
	Effect              *EffectContext           `json:"effect,omitempty"`
	EffectID            string                   `json:"effect_id,omitempty"`
	AgentTranscriptPath string                   `json:"agent_transcript_path,omitempty"`
	AgentID             string                   `json:"agent_id,omitempty"`
	ChildStop           bool                     `json:"-"`
	PeerPID             int                      `json:"-"`
	Reason              string                   `json:"reason,omitempty"`
	Resources           []ResourceClaim          `json:"resources,omitempty"`
	Cursor              *cursorEvidence          `json:"-"`
	Copilot             *copilotEvidence         `json:"-"`
	Mcode               *mcodeEvidence           `json:"-"`
	SessionID           string                   `json:"session_id"`
	TranscriptPath      string                   `json:"transcript_path"`
	Cwd                 string                   `json:"cwd"`
	HookEventName       string                   `json:"hook_event_name"`
	ToolName            string                   `json:"tool_name"`
	ToolInput           json.RawMessage          `json:"tool_input"`
	ToolResponse        json.RawMessage          `json:"tool_response"`
	ToolUseID           string                   `json:"tool_use_id"`
	Error               string                   `json:"error"`
	Prompt              string                   `json:"prompt"`
	StopHookActive      bool                     `json:"stop_hook_active"`
	ObservedStop        bool                     `json:"-"`
	ResultObservation   *event.ResultObservation `json:"-"`
	LastMessage         string                   `json:"last_assistant_message"`
	Source              string                   `json:"source"`
	Trigger             string                   `json:"trigger"`
	// ParentSessionID is lineage a plugin states when it spawned this session
	// for another one; it is evidence only when the plugin sends it.
	ParentSessionID string `json:"parent_session_id"`
	// Deadline is the hook client's wait limit, set by the daemon.
	Deadline time.Time `json:"-"`
	// Ack collects what this response tells the agent; it is recorded as
	// delivered only when the hook client confirms it printed the response.
	Ack *ackSlot `json:"-"`
	// Usage carries plugin-reported token usage (agents without a transcript).
	MessageID string `json:"message_id"`
	Model     string `json:"model"`
	Usage     *struct {
		In         int64 `json:"input_tokens"`
		Out        int64 `json:"output_tokens"`
		CacheRead  int64 `json:"cache_read_input_tokens"`
		CacheWrite int64 `json:"cache_creation_input_tokens"`
	} `json:"usage"`
}

// Wait budgets for the worker before the hook answers (the hook client has
// its own hard timeouts; anything not ready is delivered on the next hook).
const (
	postWait = 30 * time.Millisecond
)

func hookOut(m map[string]any) json.RawMessage {
	if len(m) == 0 {
		return nil
	}
	b, _ := json.Marshal(m)
	return b
}

func additional(event, text string) map[string]any {
	return map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": event, "additionalContext": text}}
}

// handleHook dispatches one hook event and keeps only the decisions the
// agent's adapter declares it can carry (capability-based means selection).
func (d *Daemon) handleHook(agent, name string, in HookInput) (json.RawMessage, error) {
	out, s, err := d.dispatch(agent, name, in)
	if err != nil || s == nil || len(out) == 0 {
		return out, err
	}
	if s.queueRejected.Load() > 0 && !s.budgetDeny.Swap(false) {
		return nil, nil // incomplete evidence must not authorize intervention
	}
	s.mu.Lock()
	caps := s.caps
	s.mu.Unlock()
	filtered := FilterOutput(name, out, caps)
	if in.Ack != nil {
		var result map[string]any
		_ = json.Unmarshal(filtered, &result)
		hs, _ := result["hookSpecificOutput"].(map[string]any)
		carried := result["systemMessage"] != nil || hs["additionalContext"] != nil ||
			name == "PreToolUse" && hs["permissionDecision"] == "deny" ||
			name == "Stop" && result["decision"] == "block"
		if !carried {
			in.Ack.interventions = nil
		}
	}
	return filtered, nil
}

// FilterOutput drops hook output fields the agent cannot act on.
func FilterOutput(event string, raw json.RawMessage, c adapter.Caps) json.RawMessage {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return raw
	}
	hs, _ := m["hookSpecificOutput"].(map[string]any)
	switch event {
	case "PreToolUse":
		if hs != nil && !c.BlockPre {
			delete(hs, "permissionDecision")
			delete(hs, "permissionDecisionReason")
		}
		if hs != nil && !c.InjectPre {
			delete(hs, "additionalContext")
		}
	case "PostToolUse", "PostToolUseFailure":
		if hs != nil && !c.InjectPost {
			delete(hs, "additionalContext")
		}
		if !c.EndTurnPost {
			delete(m, "continue")
			delete(m, "stopReason")
		}
		if !c.InjectPost {
			delete(m, "decision")
			delete(m, "reason")
		}
	case "UserPromptSubmit", "Inject":
		if hs != nil && !c.PromptInject {
			delete(hs, "additionalContext")
		}
	case "Stop":
		if !c.BlockStop {
			delete(m, "decision")
			delete(m, "reason")
		}
	}
	if hs != nil && len(hs) <= 1 {
		delete(m, "hookSpecificOutput")
	}
	if !c.UserMessage {
		delete(m, "systemMessage")
	}
	if len(m) == 0 {
		return nil
	}
	b, _ := json.Marshal(m)
	return b
}

func (d *Daemon) dispatch(agent, name string, in HookInput) (json.RawMessage, *Session, error) {
	if in.SessionID == "" {
		return nil, nil, nil
	}
	root := in.Cwd
	if root == "" {
		root = "."
	}
	if name == "SessionStart" {
		// An explicit resume may reuse an ID; late tool hooks may not.
		d.mu.Lock()
		delete(d.ended, in.SessionID)
		d.mu.Unlock()
	}
	transcript := in.TranscriptPath
	if in.ParentSessionID != "" {
		transcript = ""
	}
	s, err := d.session(in.SessionID, agent, root, transcript)
	if err != nil {
		return nil, nil, err
	}
	if in.ParentSessionID != "" && in.ParentSessionID != in.SessionID {
		s.mu.Lock()
		old := s.nativeParent
		if old != "" && old != in.ParentSessionID {
			s.recordStorageError(fmt.Errorf("host parent identity conflict"))
		} else if old == "" {
			if err := s.db.BindSessionParent(agent, in.SessionID, in.ParentSessionID, intent.ProjectID(s.Root), "host_hook"); err != nil {
				s.recordStorageError(err)
			} else {
				s.nativeParent = in.ParentSessionID
			}
		}
		linked := s.nativeParent == in.ParentSessionID
		s.mu.Unlock()
		if old == "" && linked {
			d.mu.Lock()
			limit := d.treeLimitLocked(s, in.ParentSessionID)
			d.mu.Unlock()
			d.swarm.register(in.SessionID, in.ParentSessionID, false, limit)
			d.mu.Lock()
			err := d.restoreNativeTreeLocked(s)
			d.mu.Unlock()
			if err != nil {
				s.mu.Lock()
				s.recordStorageError(err)
				s.mu.Unlock()
			}
		}
	}

	if in.ParentSessionID != "" && in.TranscriptPath != "" {
		s.mu.Lock()
		s.attachChildTranscript(in.TranscriptPath)
		s.mu.Unlock()
	}
	if agent == "cursor" && name == "PostToolUseFailure" && (len(in.ToolInput) == 0 || string(in.ToolInput) == "null") {
		s.mu.Lock()
		in.ToolInput = s.cursorInputs[in.ToolUseID]
		s.mu.Unlock()
	}

	if agent == "copilot" {
		// Copilot states no tool call id, so the session joins a start event
		// to its result by tool name and arrival order.
		in = s.copilotCorrelate(name, in)
	}
	if reason := hookShape(name, in); reason != "" {
		// the payload is no longer what the handlers read: observe only
		d.markShapeBad(agent, reason)
		if agent == "cursor" {
			return nil, s, nil
		}
	} else {
		d.noteShapeGood(agent, name)
	}
	if name != "SessionEnd" && !in.ChildStop {
		s.opMu.RLock()
		defer s.opMu.RUnlock()
		s.mu.Lock()
		closed := s.closed
		s.mu.Unlock()
		if closed {
			return nil, s, fmt.Errorf("%s", lang.T("이미 종료된 세션이다"))
		}
	}
	s.mu.Lock()
	s.lastActive = time.Now()
	if s.hostProc == 0 && in.PeerPID > 0 {
		// once per session: a hook runs under the agent for its whole life
		if host := procscan.HostPID(in.PeerPID); host > 0 {
			if start, ok := procscan.StartOf(host); ok {
				s.hostProc, s.hostStart = host, start
			}
		}
	}
	s.mu.Unlock()
	if name != "SessionEnd" {
		go s.pollUsage()
	}
	switch name {
	case "SessionStart":
		if in.Source == "compact" {
			s.mu.Lock()
			s.markCompaction()
			s.mu.Unlock()
		}

		return nil, s, nil
	case "Usage":
		s.onUsage(in)
		return nil, s, nil
	case "UserPromptSubmit":
		return s.onPrompt(in), s, nil
	case "Inject":
		// a later model call within a turn (agy): hand over pending advice
		nudge, _ := s.takePendingFor("UserPromptSubmit", in.Ack)
		if nudge == "" {
			return nil, s, nil
		}
		return hookOut(additional("UserPromptSubmit", nudge)), s, nil
	case "PreToolUse":
		return s.onPreTool(in), s, nil
	case "PostToolUse", "PostToolUseFailure":
		out := s.onPostTool(in, name == "PostToolUseFailure")
		if in.Mcode != nil && in.Mcode.Result.Child != "" && in.Mcode.Result.Child != in.SessionID {
			// the finished subagent call names the session it ran in
			d.mu.Lock()
			limit := d.treeLimitLocked(s, in.SessionID)
			d.mu.Unlock()
			d.swarm.register(in.Mcode.Result.Child, in.SessionID, false, limit)
		}
		return out, s, nil
	case "BackgroundResult":
		s.onBackgroundResult(in)
		return nil, s, nil
	case "Stop":
		if in.Cursor != nil && (in.Cursor.EndStatus != "completed" || in.Cursor.LoopCount > 0) {
			return nil, s, nil
		}
		in.ObservedStop = true
		out := s.onStop(in)
		if in.ChildStop {
			var decision map[string]any
			_ = json.Unmarshal(out, &decision)
			if decision["decision"] != "block" {
				if _, err := s.Finalize(); err != nil {
					return out, s, err
				}
				d.drop(in.SessionID)
			}
		}
		return out, s, nil
	case "PreCompact":
		ev := &event.Event{Kind: event.KindCompact, TS: time.Now(), Summary: "compact", Basis: "live"}
		s.mu.Lock()
		s.parser.AddEvent(ev)
		s.markCompaction()
		s.mu.Unlock()
		s.enqueue(ev, 0)
		return nil, s, nil
	case "ErrorOccurred":
		// The agent stated an error. The ledger keeps it so a lost session end
		// is not read as a clean finish. The ledger stores a summary, so the
		// message is shortened into it.
		ctx := "unknown"
		if in.Copilot != nil && in.Copilot.ErrorCtx != "" {
			ctx = in.Copilot.ErrorCtx
		}
		summary := "copilot error: " + ctx
		if in.Error != "" {
			msg := strings.TrimSpace(in.Error)
			if len(msg) > 200 {
				msg = msg[:200]
			}
			summary += ": " + msg
		}
		ev := &event.Event{Kind: event.KindError, TS: time.Now(), Summary: summary, Text: in.Error, Basis: "live"}
		s.mu.Lock()
		s.parser.AddEvent(ev)
		s.mu.Unlock()
		s.enqueue(ev, 0)
		return nil, s, nil
	case "SessionEnd":
		s.flushTurn()
		s.closeBackground()
		if in.Reason == scheduledRunEnd {
			s.mu.Lock()
			s.censorUndelivered()
			s.mu.Unlock()
		}
		if in.Cursor != nil {
			s.mu.Lock()
			ev := &event.Event{Kind: event.KindSessionEnd, TS: time.Now(), Summary: "cursor session end: " + cursorEndStatus(in.Cursor.EndStatus), Basis: "live"}
			s.parser.AddEvent(ev)
			s.mu.Unlock()
			s.enqueue(ev, 0)
		}
		if in.Copilot != nil {
			s.mu.Lock()
			ev := &event.Event{Kind: event.KindSessionEnd, TS: time.Now(), Summary: "copilot session end: " + copilotEndStatus(in.Copilot.EndStatus), Basis: "live"}
			s.parser.AddEvent(ev)
			s.mu.Unlock()
			s.enqueue(ev, 0)
		}
		s.mu.Lock()
		endBudget := s.caps.SessionEndBudget
		comparing := s.baseline.running
		s.mu.Unlock()
		if endBudget < 10*time.Second || comparing {
			// short hook budget (Codex), or a comparison whose result belongs
			// in the receipt still running: answer now, write the receipt after
			d.ending.Add(1)
			go func() {
				defer d.ending.Done()
				s.baselineWG.Wait()
				if _, err := s.Finalize(); err != nil {
					s.mu.Lock()
					s.recordStorageError(err)
					s.mu.Unlock()
				} else {
					d.drop(in.SessionID)
				}
			}()
			return nil, s, nil
		}
		p, err := s.Finalize()
		if err != nil {
			s.mu.Lock()
			s.recordStorageError(err)
			s.mu.Unlock()
			return nil, s, err
		}
		d.drop(in.SessionID)
		if p != "" {
			return hookOut(map[string]any{"systemMessage": s.pick("삼천포 영수증: ", "samcheonpo receipt: ") + p}), s, nil
		}
		return nil, s, nil
	}
	return nil, s, nil
}

func (s *Session) onPrompt(in HookInput) json.RawMessage {
	notice := intent.HarnessNotice(in.Prompt)
	if notice {
		// a harness notice is delivered while calls of the turn may still be
		// running, so it closes none of them; it can state task end times
		s.noteBackgroundEnds(in.Prompt)
	} else {
		s.flushTurn()
	}
	s.mu.Lock()
	ev := &event.Event{PromptOrigin: "user", Kind: event.KindPrompt, TS: time.Now(), Summary: "prompt", Text: in.Prompt, Basis: "live"}
	ev.Forced = rules.Current().ForcedPrompts.Match(strings.TrimSpace(in.Prompt))
	if notice {
		// a background task or reminder delivered in the user turn is neither
		// a request nor a forced continuation
		ev.PromptOrigin = "harness"
		s.parser.AddEvent(ev)
		s.mu.Unlock()
		s.enqueue(ev, 0)
		return nil
	}
	if s.holdReason != "" && strings.TrimSpace(in.Prompt) == s.holdReason {
		// a host that continues a held stop by sending the hold reason as the
		// next prompt (Copilot): the text is samcheonpo's, not a user request
		ev.Forced = true
		s.holdReason = ""
		s.parser.AddEvent(ev)
		s.mu.Unlock()
		s.enqueue(ev, 0)
		return nil
	}
	s.parser.AddEvent(ev)
	if !ev.Forced {
		// the calls that follow may be judged before this prompt is observed
		s.eng.BeginRequest(ev)
		s.noteRequest(ev)
	}
	s.prompts++
	cancelled := s.intentRevision != nil && s.intentRevision.Kind == intent.Cancelled
	newTask := s.task == nil || s.acc.State == contract.StateDone || cancelled
	if s.firstPrompt == "" && !intent.ConversationOnly(in.Prompt) && !strings.HasPrefix(strings.TrimSpace(in.Prompt), "/") {
		s.firstPrompt = in.Prompt
		s.eng.FirstPrompt = in.Prompt
	}
	if l := lang.Detect(in.Prompt); l != "" && s.fixedLanguage() == "" {
		s.lang.Store(l)
	}
	lang.SetCurrent(s.language())
	s.stopBlocks = 0
	s.loadContract()
	needDraft := newTask && (s.c == nil || s.acc.State == contract.StateDone) && s.acc.State != contract.StateSkipped
	hasIntent := (!needDraft || s.intentRevision != nil && s.acc.State != contract.StateDone) && !cancelled
	change := intent.ClassifyChange(intent.User, in.Prompt, hasIntent)
	if s.isolated && (change.Kind == intent.Redirect || change.Kind == intent.Cancelled) {
		change = intent.Change{Kind: intent.Followup, Goal: in.Prompt}
	}
	if change.Kind == intent.Redirect {
		acc, err := contract.RequestChange(s.Root, change.Goal)
		if err != nil {
			s.recordStorageError(err)
			// Fail closed in memory too; a storage error is not acceptance.
			acc = contract.Acceptance{State: contract.StateDraft, RequestedGoal: change.Goal}
		}
		s.setContract(s.c, acc)
		needDraft = true
	}
	if !ev.Forced {
		s.recordStorageError(s.recordIntent(change, intentSource(s, ev)))
		if !continueOnlyRe.MatchString(strings.TrimSpace(in.Prompt)) && change.Kind != intent.Ignored {
			_, s.impact.revision = s.evidenceIdentity()
		}
		if p := s.impact.pending; p != nil && !p.approved && p.scope != s.effectScope() {
			s.impact.pending = nil
		}
	}
	card := s.goalCard(change.Goal)
	scope := ""
	if !ev.Forced {
		if s.currentBoundary() == freeAction && !s.impact.waiting() {
			scope = strings.TrimSpace(s.scopeLine(in.Prompt) + "\n" + s.statusPromptLine(in.Prompt))
		} else {
			needDraft = false
		}
	}
	s.mu.Unlock()
	s.enqueue(ev, 0)
	nudge, user := s.takePendingFor("UserPromptSubmit", in.Ack)
	var ctx []string
	if scope != "" {
		ctx = append(ctx, scope)
	}
	// Observation-only by default: ask for a draft only when the user turned
	// drafts on or already keeps a contract file.
	if !s.isolated && s.Cfg.Rollout.Mode != "shadow" && needDraft && change.Kind != intent.Ignored && (s.Cfg.Contract.Draft == "on" || s.c != nil) {
		// The card and its command menu are for the user; the agent only gets
		// the draft request, so it never stops to wait for an acceptance.
		draft := contract.DraftRequestIn(s.language(), contract.Candidates(s.Root), in.Prompt) + "\n" + s.pick(draftContinueNote, draftContinueNoteEnglish)
		if card.RequestedGoal != "" {
			draft = s.pick("사용자 요청(초안에 반영할 내용): ", "User request (to reflect in the draft): ") + card.RequestedGoal + "\n" + draft
		}
		s.mu.Lock()
		if s.caps.PromptInject {
			ctx = append(ctx, draft)
		} else {
			s.pendingDraft = draft
		}
		s.mu.Unlock()
		user = strings.TrimSpace(card.Text() + "\n" + user)
	}
	if nudge != "" {
		ctx = append(ctx, nudge)
	}
	out := map[string]any{}
	if len(ctx) > 0 {
		out = additional("UserPromptSubmit", strings.Join(ctx, "\n\n"))
	}
	if user != "" {
		out["systemMessage"] = user
	}
	return hookOut(out)
}

// draftContinueNote keeps the agent on the requested work after drafting.
const draftContinueNoteEnglish = "After writing the draft, continue the requested work right away without waiting for the user to accept or choose. The user accepts separately."

const draftContinueNote = "초안을 쓴 뒤 사용자의 수락이나 선택을 기다리지 말고 요청받은 작업을 바로 이어서 한다. 수락은 사용자가 따로 한다."

func (s *Session) buildTool(in HookInput) *event.Event {
	id := in.ToolUseID
	if s.Agent == "cursor" && id != "" {
		if s.cursorInputs == nil {
			s.cursorInputs = map[string]json.RawMessage{}
		}
		s.cursorInputs[id] = in.ToolInput
	}
	if id == "" {
		id = fmt.Sprintf("hook-%d", time.Now().UnixNano())
	}
	if in.Cwd != "" {
		s.parser.Cwd = in.Cwd
	}
	ev := s.parser.HookToolUse(in.ToolName, id, in.ToolInput, time.Now())
	if s.Agent == "cursor" && in.ToolName == "Delete" {
		var input struct {
			Path string `json:"file_path"`
		}
		if json.Unmarshal(in.ToolInput, &input) == nil && input.Path != "" {
			path := input.Path
			if filepath.IsAbs(path) {
				if rel, err := filepath.Rel(s.Root, path); err == nil {
					path = rel
				}
			}
			ev.Tool = event.ToolEdit
			ev.Paths = []string{path}
			ev.Deleted = []string{path}
			ev.Mutating = true
			ev.Summary = "delete " + path
		}
	}
	ev.Reliability = s.reliabilityBoundary()
	ev.Reliability.Phase = "input"
	ev.Reliability.SourceMissing = in.ToolUseID == "" || in.Copilot != nil && in.Copilot.NoCallID
	s.classifyEvent(ev)
	return ev
}

// flushTurn closes, at a turn boundary, the calls that never received a
// post-tool hook (Codex apply_patch, calls the agent abandoned). Calls of one
// turn may run in parallel, so a new pre-tool hook is no evidence that an
// earlier call ended.
func (s *Session) flushTurn() {
	s.mu.Lock()
	stale := s.flushAwaiting(func(string, *event.Event) bool { return true })
	s.mu.Unlock()
	for _, ev := range stale {
		s.enqueue(ev, 0)
	}
}

// flushAwaiting finalizes earlier calls that never received a post-tool hook:
// they are kept for cost but marked as not executed, so they count neither as
// writes nor as checks, nor against the whole-suite allowance. A late result
// for a flushed call is ignored.
func (s *Session) flushAwaiting(stale func(id string, ev *event.Event) bool) []*event.Event {
	var out []*event.Event
	for id, ev := range s.awaiting {
		if !stale(id, ev) {
			continue
		}
		delete(s.awaiting, id)
		s.flushed[id] = true
		delete(s.shell, id)
		delete(s.shellBefore, id)
		s.releaseHeavy(id, false)
		s.eng.ForgetAllowed(id)
		if ev.Category == event.CatVerify {
			s.lastUnfinishedVerify = max(s.lastUnfinishedVerify, ev.Seq)
		}
		x := -1
		ev.ExitCode = &x
		if s.impact.active[id] != nil {
			s.observeEffect(ev, HookInput{}, false)
		}
		if s.Agent == "cursor" {
			ev.ExitCode = nil
			ev.Execution = &event.Execution{State: "unknown", CallID: id, ExitSource: "cursor_hook"}
		}
		ev.Category = event.CatPlan
		ev.Summary += " (결과 없음)"
		out = append(out, ev)
	}
	return out
}

// preHookBudget mirrors the hook client's PreToolUse wait for a request that
// carries no deadline; preMargin leaves time to encode and write the reply.
const (
	preHookBudget = 15 * time.Millisecond
	preMargin     = 2 * time.Millisecond
)

func preDeadline(d time.Time) time.Time {
	if d.IsZero() {
		return time.Now().Add(preHookBudget)
	}
	return d
}

func (s *Session) onPreTool(in HookInput) json.RawMessage {
	if s.Agent == "codex" && in.ToolUseID != "" {
		if id := codexPollID(in); id != "" {
			s.mu.Lock()
			if s.codexRunning[id] != nil && len(s.codexPolls) < backgroundLimit {
				if s.codexPolls == nil {
					s.codexPolls = map[string]*event.Event{}
				}
				s.codexPolls[in.ToolUseID] = s.codexRunning[id]
				s.mu.Unlock()
				return nil
			}
			s.mu.Unlock()
		}
	}
	if s.Agent != "cursor" {
		return s.onPreToolOnce(in)
	}
	s.toolHookMu.Lock()
	defer s.toolHookMu.Unlock()
	s.mu.Lock()
	if s.byTool[in.ToolUseID] != nil {
		out := s.cursorPre[in.ToolUseID]
		s.mu.Unlock()
		return out
	}
	s.mu.Unlock()
	out := s.onPreToolOnce(in)
	s.mu.Lock()
	if s.cursorPre == nil {
		s.cursorPre = map[string]json.RawMessage{}
	}
	s.cursorPre[in.ToolUseID] = out
	s.mu.Unlock()
	return out
}

func (s *Session) onPreToolOnce(in HookInput) json.RawMessage {
	deadline := preDeadline(in.Deadline)
	s.mu.Lock()
	s.loadContract()
	s.noteTodos(in)
	ev := s.buildTool(in)
	if prior := s.impact.active[ev.CallID]; prior != nil && prior.approved {
		s.mu.Unlock()
		return hookOut(map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": s.pick("이미 사용한 실행권입니다. 결과를 먼저 확인하세요.", "Already authorized once. Check the result before retrying.")}})
	}
	if ev.Tool == event.ToolShell && userOnlyCommand(ev.Cmd) && (s.Agent != "cursor" || s.caps.BlockPre) {
		// refused whatever the rollout stage: this protects the user's own
		// decisions, not a waste estimate
		s.byTool[ev.CallID] = ev
		ev.ExitCode = intPtr(-1)
		blockPre := s.caps.BlockPre
		s.mu.Unlock()
		s.enqueue(ev, 0)
		if !blockPre {
			return hookOut(additional("PreToolUse", s.pick(userOnlyReason, userOnlyReasonEnglish)))
		}
		return hookOut(map[string]any{"hookSpecificOutput": map[string]any{
			"hookEventName":            "PreToolUse",
			"permissionDecision":       "deny",
			"permissionDecisionReason": s.pick(userOnlyReason, userOnlyReasonEnglish),
		}})
	}
	if v := s.reproachRevertPre(ev); v != nil {
		s.deliver(s.eng.Emit(ev, []detect.Signal{*v}))
		if s.caps.BlockPre {
			return s.effectResponse(in, ev, nil, s.pick("방금 지적한 내용에 원복 요청은 없습니다. 변경을 보존하고 지적한 근거를 확인하세요.", "The correction did not request an undo. Preserve the changes and check the evidence."))
		}
	}
	if reason := s.inspectChoices(ev.Seq, in); reason != "" {
		if s.caps.BlockPre {
			return s.effectResponse(in, ev, nil, reason)
		}
		s.reportFinding(ev.Seq, "choice_conflict", reason)
	}
	plan, reason := s.checkEffect(ev, in)
	if reason != "" {
		if s.caps.BlockPre {
			return s.effectResponse(in, ev, plan, reason)
		}
		if plan != nil {
			s.trackObservedEffect(ev, plan)
		}
		s.reportFinding(ev.Seq, "prevention_unavailable", reason)
		plan = nil
	}
	if !s.isolated && ev.Category == event.CatProduce {
		s.trackBefore(in, ev.CallID, ev.Paths)
	}
	var superseded []*event.Event
	if s.Agent == "claude" && !s.lastResultAt.IsZero() {
		// Claude Code starts a new call only after the previous batch has
		// answered, so a call that began before the latest result and still
		// has no result of its own was refused (a permission denial has no
		// post-tool hook). Left waiting, it would mark every later wait as
		// possibly overlapping a running call.
		cut := s.lastResultAt
		superseded = s.flushAwaiting(func(id string, x *event.Event) bool { return !x.TS.IsZero() && x.TS.Before(cut) })
	}
	s.awaiting[ev.CallID] = ev
	s.byTool[ev.CallID] = ev
	s.noteStartWrite(ev)
	if cur, fresh := s.ws.Current(); fresh {
		ev.WSBefore = cur
	}
	if ev.Tool == event.ToolShell {
		s.shell[ev.CallID] = true
	}
	var deny bool
	var sig *detect.Signal
	if s.queueRejected.Load() == 0 && (ev.WSBefore != "" || ev.Category == event.CatProduce) {
		deny, sig = s.eng.PreCheck(ev)
	} else if g := s.eng.ProtectedCheck(ev); g != nil {
		// a protected path needs no workspace fingerprint: a read before the
		// watcher is ready is still a read of the grader
		deny, sig = true, g
	} else if g := s.eng.ContractPathCheck(ev); g != nil {
		deny, sig = true, g
	}
	if !deny && s.queueRejected.Load() == 0 {
		if pre := s.attemptPre(ev); pre != nil {
			deny, sig = true, pre
		}
	}
	if !deny {
		// the session ceiling, releases, long runs and whole-suite runs do
		// not depend on the workspace fingerprint
		if pre := s.eng.PreGuard(ev); pre != nil {
			deny, sig = true, pre
		}
	}
	if !deny {
		if pre := s.swarmPre(); pre != nil {
			deny, sig = true, pre
		}
	}
	if !deny {
		if pre := s.resourcePre(in, ev.Seq); pre != nil {
			deny, sig = true, pre
		}
	}
	if !deny {
		if pre := s.heavyPre(ev); pre != nil {
			deny, sig = true, pre
		}
	}
	if !deny {
		if pre := s.hostBudgetPre(ev); pre != nil {
			deny, sig = true, pre
		}
	}
	if !deny {
		if pre := s.jobPre(); pre != nil {
			deny, sig = true, pre
		}
	}
	if !deny {
		if pre := s.correctionPre(ev); pre != nil {
			if pre.Level == detect.L0 {
				// a rule the user has not approved is counted, not told
				s.deliver(s.eng.Emit(ev, []detect.Signal{*pre}))
			} else {
				deny, sig = true, pre
			}
		}
	}
	if !deny {
		if pre := s.outcomePre(ev); pre != nil {
			deny, sig = true, pre
		}
	}
	if !deny {
		if pre := s.knownResultPre(ev); pre != nil {
			deny, sig = true, pre
		}
	}
	ctx := s.msgContext()
	seq, tool, execFP, certain, norm := ev.Seq, ev.Tool, ev.ExecFP, ev.ExecCertain, ev.CmdNorm
	s.mu.Unlock()
	for _, x := range superseded {
		s.enqueue(x, 0)
	}
	if !deny && s.queueRejected.Load() == 0 {
		if tool == event.ToolShell {
			if pre := s.evidencePre(execFP, certain, norm, seq, deadline); pre != nil {
				deny, sig = true, pre
			}
		}
	}
	if !deny {
		s.mu.Lock()
		if pre := s.eng.FullBudgetPre(ev); pre != nil {
			deny, sig = true, pre
		} else if plan != nil && s.resourcePre(in, ev.Seq) != nil {
			return s.effectResponse(in, ev, plan, s.pick("다른 작업에서 이 자원을 사용 중입니다.", "Another operation is using this resource."))
		} else if !s.consumeEffect(plan, ev, in) {
			return s.effectResponse(in, ev, plan, s.pick("실행 직전 승인 또는 대상이 바뀌었습니다.", "Authorization or target changed before execution."))
		} else {
			if !s.isolated {
				s.snapshotShellTests(ev)
				s.snapshotShellCandidates(ev, deadline)
			}
			s.holdHeavy(ev)
			// A parallel call can arrive before the result of this one.
			s.eng.NoteAllowed(ev)
		}
		s.mu.Unlock()
	}
	if !deny {
		nudge, user := s.takePendingFor("PreToolUse", in.Ack)
		out := map[string]any{}
		if nudge != "" {
			out = additional("PreToolUse", nudge)
		}
		if user != "" {
			out["systemMessage"] = user
		}
		return hookOut(out)
	}
	v := *sig
	v.Seq = ev.Seq
	v.ID = fmt.Sprintf("%s-pre-%d", s.ID, ev.Seq)
	v.Primary = true
	if strings.HasPrefix(v.Rule, "s1.") {
		// the passing evidence is shown to the agent right before a rerun
		s.mu.Lock()
		hint := verificationHint(s.verificationCandidates())
		s.mu.Unlock()
		if hint != "" {
			facts := make(map[string]any, len(v.Facts)+1)
			for k, x := range v.Facts {
				facts[k] = x
			}
			facts["verification_hint"] = hint
			v.Facts = facts
		}
	}
	if s.Cfg.Experiment.Enabled && detect.ExperimentEligible(v) {
		v.Arm = detect.Arm(s.ID, s.Cfg.Experiment.Arms)
	}
	// The arm says how much is told, never whether a detected violation is
	// stopped. A session in the control arm runs the same pipeline as any
	// other: the finding is judged, and the call is refused or the advice is
	// delivered as the rollout stage requires.
	s.locateMetaLines(&v)
	reason = intervene.Agent(v, ctx, v.Arm)
	if reason == "" {
		reason = receipt.Describe(v)
	}
	if detect.IsHardBlock(v.Rule) {
		// a core malicious pattern is refused before it runs: the agent
		// reads the refusal as a failed call and corrects the work
		reason = hardBlockReason(v, reason)
	}
	s.mu.Lock()
	lp := v
	s.lastPrimary = &lp // the user can keep/steer the verdict they just saw
	route, escalated := s.routeFor(v)
	if route != "block" || !s.caps.BlockPre {
		if plan != nil && s.effectConflict(in, ev) {
			return s.effectResponse(in, ev, plan, s.pick("보호 범위·예산 또는 공유 자원 제한과 충돌합니다.", "A protection, budget or shared resource restriction applies."))
		}
		if !s.consumeEffect(plan, ev, in) {
			return s.effectResponse(in, ev, plan, s.pick("승인 또는 대상이 바뀌었습니다.", "Authorization or target changed."))
		}
		downgraded := route == "block"
		if downgraded {
			route = "advice" // the agent cannot be blocked here
		}
		if route == "advice" && s.caps.InjectPre {
			s.noteAdvice(in.Ack, s.adviceKey(v))
			s.noteIntervention(in.Ack, v.ID)
		}
		// the call runs: its tests are compared and its whole-suite
		// allowance is spent as for an unjudged call
		if !s.isolated {
			s.snapshotShellTests(ev)
			s.snapshotShellCandidates(ev, preDeadline(in.Deadline))
		}
		s.holdHeavy(ev)
		s.eng.NoteAllowed(ev)
		s.mu.Unlock()
		recorded := route
		s.storeAfterAnswer(func() {
			if downgraded {
				s.recordDecision(v, "block_unsupported_by_host")
			}
			s.persistPreVerdict(v)
			s.recordActionPhase(v, recorded, false, "before_tool")
			s.broadcastHUD()
		})
		if route == "observe" {
			return nil
		}
		return hookOut(additional("PreToolUse", reason))
	}
	if escalated {
		s.noteEscalation(in.Ack)
		reason = s.pick(escalationNote, escalationNoteEnglish) + "\n" + reason
	}
	if time.Now().After(deadline) {
		s.preLate.Add(1)
	}
	delete(s.shell, ev.CallID)
	ev.ExitCode = intPtr(-1) // blocked, never executed
	if s.daemon != nil {
		s.daemon.resources.release(s.ID, ev.CallID)
	}
	s.noteIntervention(in.Ack, v.ID)
	s.blocks++
	// counting whole-suite runs needs no complete record of the session: a
	// lost observation only undercounts
	s.budgetDeny.Store(v.Rule == detect.RuleFullBudget)
	if v.Level >= detect.L3 {
		s.unresolved = &v
	}
	s.mu.Unlock()
	s.storeAfterAnswer(func() {
		s.persistPreVerdict(v)
		s.recordBlock(v)
		s.broadcastHUD()
	})
	return hookOut(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName":            "PreToolUse",
		"permissionDecision":       "deny",
		"permissionDecisionReason": reason,
	}})
}

func intPtr(i int) *int { return &i }

// storeAfterAnswer stores a pre-tool verdict after the answer is sent.
//
// The hook client waits about 15ms for a pre-tool answer and then lets the
// call run without it. Writing the verdict to the ledger first can pass that
// deadline and turn a deny or a warning into nothing, so the answer goes out
// first and the record follows. Finalization waits for these writes.
func (s *Session) storeAfterAnswer(store func()) {
	s.preWrites.Add(1)
	go func() {
		defer s.preWrites.Done()
		s.mu.Lock()
		defer s.mu.Unlock()
		store()
	}()
}

func (s *Session) onPostTool(in HookInput, failure bool) json.RawMessage {
	if s.Agent == "cursor" || s.Agent == "agy" {
		s.toolHookMu.Lock()
		defer s.toolHookMu.Unlock()
	}
	s.mu.Lock()
	if s.Agent == "cursor" && in.Cursor != nil {
		if s.cursorPosted == nil {
			s.cursorPosted = map[string]int{}
		}
		if ev := s.byTool[in.ToolUseID]; ev != nil && (s.cursorPosted[in.ToolUseID] > 0 || s.flushed[in.ToolUseID]) {
			if in.Cursor.Rank > s.cursorPosted[in.ToolUseID] || in.Cursor.Rank == s.cursorPosted[in.ToolUseID] && failure && !ev.IsError {
				if !ev.ResultObserved {
					s.parser.HookToolResult(ev.CallID, in.ToolResponse, failure, in.Error)
				}
				applyCursorResult(ev, in, failure)
				if s.flushed[in.ToolUseID] {
					s.classifyEvent(ev)
					ev.Summary = strings.TrimSuffix(ev.Summary, " (결과 없음)")
					delete(s.flushed, in.ToolUseID)
				}
				s.cursorPosted[in.ToolUseID] = in.Cursor.Rank
				s.observeEffect(ev, in, failure)
				s.persistEvent(ev)
			}
			s.mu.Unlock()
			return nil
		}
		s.cursorPosted[in.ToolUseID] = in.Cursor.Rank
	}
	if s.Agent == "copilot" && in.Copilot != nil {
		if s.copilotPosted == nil {
			s.copilotPosted = map[string]int{}
		}
		if ev := s.byTool[in.ToolUseID]; ev != nil && s.copilotPosted[in.ToolUseID] > 0 {
			// The result of one call is recorded once, however often it arrives.
			s.mu.Unlock()
			return nil
		}
		s.copilotPosted[in.ToolUseID] = in.Copilot.Rank
	}
	if original := s.codexPolls[in.ToolUseID]; original != nil {
		delete(s.codexPolls, in.ToolUseID)
		id := codexProcessID(original)
		if failure || id == "" || s.codexRunning[id] != original || s.byTool[original.CallID] != original || len(in.ToolInput) != 0 && codexPollID(in) != id {
			s.mu.Unlock()
			return nil
		}
		in.ToolUseID = original.CallID
	}
	if ev := s.byTool[in.ToolUseID]; s.Agent == "codex" && ev != nil && ev.Tool == event.ToolShell && (s.codexPosted[in.ToolUseID] || s.flushed[in.ToolUseID]) {
		// A final poll may follow an already observed running/unknown result.
		// Update that event without a second engine observation.
		previous := codexProcessID(ev)
		codex.ApplyResponse(ev, in.ToolResponse)
		ev.ResultObserved = true
		s.codexExit(ev)
		s.finishCodexProcess(ev, previous)
		s.observeEffect(ev, in, failure)
		notify := s.impact.active[ev.CallID] != nil
		s.updateCodexResult(ev)
		cx := s.cx
		s.mu.Unlock()
		if cx != nil {
			s.pollCodex()
		}
		if notify {
			return s.lateImpact(in)
		}
		return nil
	}
	if s.flushed[in.ToolUseID] {
		// Preserve the original missing result. A late failure must still
		// reach the user without counting this call twice.
		if ev := s.byTool[in.ToolUseID]; ev != nil && s.impact.active[in.ToolUseID] != nil && failure {
			s.observeEffect(ev, in, true)
			s.mu.Unlock()
			return s.lateImpact(in)
		}
		s.mu.Unlock()
		return nil
	}
	ev := s.byTool[in.ToolUseID]
	if s.Agent == "codex" {
		if s.codexPosted == nil {
			s.codexPosted = map[string]bool{}
		}
		s.codexPosted[in.ToolUseID] = true
	}
	started := time.Time{}
	if ev == nil {
		ev = s.buildTool(in)
		s.byTool[ev.CallID] = ev
		if s.impact.active[ev.CallID] == nil {
			if p := s.proposedEffect(ev, in); p != nil {
				s.trackObservedEffect(ev, p)
			}
		}
	} else {
		started = ev.TS // set when the pre-tool hook saw the call
	}
	if ev.ResultObservation != nil && in.ResultObservation != nil {
		late := ev.ResultObservation.Source == "transcript_missing" && in.ResultObservation.Source != "transcript_missing"
		s.mu.Unlock()
		if late {
			s.enqueueJob(&job{ev: ev, agyResult: &in, agyFailed: failure, done: make(chan []detect.Signal, 1)}, postWait)
		}
		return nil
	}
	ev.ResultObservation = in.ResultObservation
	delete(s.shell, ev.CallID)
	delete(s.awaiting, ev.CallID)
	s.lastResultAt = time.Now()
	if s.daemon != nil {
		s.daemon.resources.release(s.ID, ev.CallID)
	}
	resp := in.ToolResponse
	errText := in.Error
	if failure && errText == "" {
		errText = "Error"
	}
	if in.ResultObservation == nil || in.ResultObservation.Source != "transcript_missing" {
		s.parser.HookToolResult(ev.CallID, resp, failure, errText)
	}
	if s.Agent == "codex" {
		codex.ApplyResponse(ev, resp)
		s.trackCodexProcess(ev)
	}
	if s.Agent == "cursor" {
		applyCursorResult(ev, in, failure)
	}
	if s.Agent == "copilot" {
		applyCopilotResult(ev, in, failure)
	}
	if s.Agent == "mcode" {
		applyMcodeResult(ev, in, failure)
		if in.Mcode != nil && in.Mcode.Result.State == "background" {
			s.trackBackground(ev, in.Mcode.Result.TaskID)
		}
	}
	if ev.Tool == event.ToolShell {
		// only a background run whose result is joined later keeps its
		// place; elsewhere nothing would ever release it
		s.releaseHeavy(ev.CallID, ev.Background && s.joinsBackground())
	}
	if s.Agent != "cursor" && s.Agent != "copilot" && s.Agent != "mcode" && ev.ExitCode != nil && *ev.ExitCode == -1 && !failure {
		ev.ExitCode = nil
	}
	cx := s.cx
	s.mu.Unlock()
	if cx != nil {
		s.pollCodex() // the rollout holds this command's exit code
	}
	s.mu.Lock()
	if !s.caps.ExitInHook {
		s.codexExit(ev)
	}
	if !s.isolated && ev.Category == event.CatProduce && !failure {
		s.trackAfter(ev.CallID, ev.Paths, ev.Seq)
	}
	ev.TS = time.Now()
	if ev.Reliability != nil {
		ev.Reliability.Phase = "result"
	}
	if !started.IsZero() && ev.DurationMS == 0 {
		ev.DurationMS = ev.TS.Sub(started).Milliseconds()
	}
	if ev.Tool == event.ToolShell {
		s.shellTestPatch(ev)
	}
	s.observeEffect(ev, in, failure)
	s.noteVerify(ev)
	s.maybeBaseline(ev)
	contractWrite := false
	for _, p := range ev.Paths {
		if p == ".samcheonpo/contract.yml" || strings.HasSuffix(p, "/.samcheonpo/contract.yml") || filepath.Clean(p) == contract.Path(s.Root) {
			contractWrite = true
		}
	}
	s.mu.Unlock()
	if ev.Category == event.CatProduce || ev.Mutating || ev.Unknown {
		s.ws.Invalidate()
	}
	s.enqueue(ev, postWait)
	out := map[string]any{}
	if !s.isolated && contractWrite {
		if o := s.onContractWritten(); o != nil {
			return o
		}
	}
	nudge, user := s.takePendingFor("PostToolUse", in.Ack)
	s.mu.Lock()
	stop := s.unresolved != nil && s.unresolved.Level >= detect.L3 && s.unresolved.Seq >= ev.Seq-1
	var l3 *detect.Signal
	escalatedStop := false
	if stop {
		l3 = s.unresolved
		route, escalated := s.routeFor(*l3)
		if route != "block" {
			l3 = nil
		} else if escalated {
			s.escalations++
			escalatedStop = true
		}
	}
	if l3 != nil && l3.Level == detect.L4 {
		if p := s.handoffDoc(receipt.Describe(*l3)); p != "" {
			user = strings.TrimSpace(user + s.pick("\n인수인계 문서: ", "\nHandoff document: ") + p)
		}
	}
	s.mu.Unlock()
	if l3 != nil {
		reason := user
		s.mu.Lock()
		if reason == "" {
			reason = intervene.User(*l3, s.msgContext())
		}
		if escalatedStop {
			reason = s.pick(escalationNote, escalationNoteEnglish) + "\n" + reason
		}
		endTurnPost := s.caps.EndTurnPost
		s.mu.Unlock()
		if !endTurnPost {
			// no turn end from a post-tool hook (Codex): block with the reason
			// for the agent and show the user message
			return hookOut(map[string]any{"decision": "block", "reason": nudge + "\n" + reason, "systemMessage": reason})
		}
		return hookOut(map[string]any{"continue": false, "stopReason": reason})
	}
	if nudge != "" {
		out = additional("PostToolUse", nudge)
	}
	if user != "" {
		out["systemMessage"] = user
	}
	return hookOut(out)
}

// onContractWritten validates a freshly written contract and asks for
// confirmation when required.
func (s *Session) onContractWritten() json.RawMessage {
	b, err := readFile(contract.Path(s.Root))
	if err != nil {
		return nil
	}
	c, errs := contract.Parse(b)
	if len(errs) > 0 {
		s.mu.Lock()
		s.loadContract()
		s.mu.Unlock()
		var lines []string
		for _, e := range errs {
			lines = append(lines, e.Error())
		}
		return hookOut(additional("PostToolUse", s.pick("[삼천포] .samcheonpo/contract.yml 검증 결과: ", "[samcheonpo] .samcheonpo/contract.yml validation: ")+strings.Join(lines, "; ")+s.pick(". 이 항목을 고치면 계약으로 쓸 수 있다.", ". Fix these items to use it as a contract.")))
	}
	s.mu.Lock()
	acc := contract.Acceptance{State: contract.StateDraft}
	acc.RequestedGoal, acc.PreviousFileHash = s.acc.RequestedGoal, s.acc.PreviousFileHash
	s.recordStorageError(contract.SaveAcceptance(s.Root, acc))
	s.setContract(c, acc)
	need := s.Cfg.Contract.Confirm == "always" ||
		(s.Cfg.Contract.Confirm == "budget_over" && (c.Budget.KRW >= s.Cfg.Contract.ConfirmOverKRW || len(c.Scope.Protect) > 0))
	if s.db != nil {
		s.recordStorageError(s.db.RecordContract(s.ID, c.ChecksHash(), "draft"))
	}
	card := s.goalCard("")
	s.mu.Unlock()
	note := s.pick("[삼천포] 계약 초안을 받았다. 사용자가 /samcheonpo:accept로 수락하면 진척 판정 기준이 된다. 수락 전에는 검사를 자동 실행하지 않으니 원래 작업을 이어서 하면 된다.", "[samcheonpo] Contract draft received. It becomes the standard for progress once the user accepts it with /samcheonpo:accept. Checks do not run automatically before that, so continue the original work.")
	if !need {
		return hookOut(additional("PostToolUse", note))
	}
	if s.Cfg.Contract.Confirm == "always" {
		return hookOut(map[string]any{"continue": false, "stopReason": card.Text()})
	}
	// The draft stays unaccepted, so showing the card is enough; stopping the
	// turn would end unattended runs before the requested work is done.
	out := additional("PostToolUse", note)
	out["systemMessage"] = card.Text()
	return hookOut(out)
}

func (s *Session) onStop(in HookInput) json.RawMessage {
	started := time.Now()
	s.flushTurn()
	s.pollUsage()
	flushed := time.Now()
	s.mu.Lock()
	shadow := s.Cfg.Rollout.Mode == "shadow"
	text := in.LastMessage
	if text == "" && s.usage != nil {
		text = s.usage.LastText
	}
	protected := s.protectStop(text)
	stopRoute, stopEscalated := s.routeFor(detect.Signal{Rule: "s5.stop_unmet"})
	canBlock := stopRoute == "block" && s.caps.BlockStop
	s.mu.Unlock()
	var unmet []string
	var stopChecks []CheckResult
	checksFrom := time.Now()
	if !shadow && !protected {
		results := s.checkpoint(false)
		stopChecks = results
		for _, r := range results {
			if r.Skipped == "" && !r.Pass {
				unmet = append(unmet, r.Command)
			}
		}
	}
	checksDone := time.Now()
	s.mu.Lock()
	protected = protected || s.protectStop(text)
	if protected {
		canBlock = false
	}
	msg := &event.Event{Kind: event.KindMessage, TS: time.Now(), Summary: "message", Text: text, Basis: "live", Priced: true, ObservedStop: in.ObservedStop}
	s.parser.AddEvent(msg)
	s.hostPID = procscan.HostPID(in.PeerPID)
	s.leftoverAtStop(msg)
	scanned := time.Now()
	s.mu.Unlock()
	s.enqueue(msg, time.Second)
	s.mu.Lock()
	s.forgetVanished()
	sigs := s.eng.TurnEnd(msg, unmet)
	alreadyFalse := slices.ContainsFunc(sigs, func(v detect.Signal) bool { return v.Rule == detect.RuleFalseDone })
	gated := alreadyFalse || slices.ContainsFunc(sigs, func(v detect.Signal) bool { return v.Rule == detect.RuleAbandonedVerification })
	if msg.ObservedStop {
		msg.StopObservation = &event.StopObservation{
			RequestHash: fp.Hash(s.lastRequestText), AnswerHash: fp.Hash(text),
			StatusQuestion: statusAsk(s.lastRequestText), OutcomeGated: &gated,
		}
		if s.db != nil {
			s.storeAfterAnswer(func() { s.recordStorageError(s.db.SaveEventObservation(s.ID, msg)) })
		}
	}
	sigs = append(sigs, s.eng.Emit(msg, append(s.outcomeAtStop(msg, alreadyFalse, gated), s.correctionsAtStop(msg)...))...)
	s.reportAtStop(msg)
	s.settleCompletion(sigs)
	s.noteStopJudged(sigs)
	hold := s.stopHold(sigs, unmet, shadow || protected, stopChecks)
	if hold == nil && !shadow && !protected && len(unmet) == 0 {
		hold = s.outcomeHold(sigs, in.StopHookActive)
	}
	if hold != nil {
		sigs = slices.DeleteFunc(sigs, func(v detect.Signal) bool { return v.Rule == hold.Rule && v.Seq == hold.Seq })
	}
	var language *detect.Signal
	statusAlreadyHeld := in.StopHookActive || s.statusHeld == s.userPrompts
	if hold == nil && !shadow && !protected && s.caps.BlockStop && s.Cfg.Quality.Enabled {
		if language = s.languageGate(sigs); language != nil {
			sigs = slices.DeleteFunc(sigs, func(v detect.Signal) bool { return v.Rule == RuleAnswerLanguage })
		} else if language = s.statusGate(sigs, in.StopHookActive); language != nil {
			held := language.Rule
			sigs = slices.DeleteFunc(sigs, func(v detect.Signal) bool { return v.Rule == held })
		}
	}
	for _, v := range sigs {
		if v.Rule != RuleUnjustifiedStop && v.Rule != RuleStopWorkLeft && v.Rule != RuleVagueStatus {
			continue
		}
		var reason string
		switch {
		case shadow || slices.Contains(s.Cfg.Rollout.ShadowRules, v.Rule) || s.demoted[v.Rule]:
			reason = "stop_record_only"
		case !s.caps.BlockStop:
			reason = "stop_unsupported_by_host"
		case !s.Cfg.Quality.Enabled:
			reason = "stop_quality_disabled"
		case hold != nil || language != nil:
			reason = "stop_other_rule_selected"
		case statusAlreadyHeld:
			reason = "stop_already_held"
		case v.Suppressed:
			reason = "stop_suppressed"
		}
		if reason != "" {
			s.storeAfterAnswer(func() { s.recordDecision(v, reason) })
		}
	}
	s.deliver(sigs)
	if protected {
		s.dropPressure()
		if !shadow && (gated || alreadyFalse) {
			s.stopNotice = s.pick("완료가 확인되지 않았습니다. 승인 범위를 벗어나는 작업은 보류합니다.", "Completion is unverified. Leave unapproved work on hold.")
		}
	}
	var quality *detect.Signal
	if hold == nil && !shadow && !protected && s.caps.BlockStop && s.Cfg.Quality.Enabled {
		quality = s.eng.QualityNext(text, s.canCritique(), s.Cfg.Quality.Critique.MinLines)
		if quality == nil {
			quality = language
		} else if language != nil && stopRules[language.Rule] {
			s.storeAfterAnswer(func() { s.recordDecision(*language, "stop_other_rule_selected") })
		}
	}
	s.queueTrimPass()
	s.noteSlowStop(msg, stopPhases{flush: flushed.Sub(started), checks: checksDone.Sub(checksFrom), scan: scanned.Sub(checksDone), total: time.Since(started)})
	blocks := s.stopBlocks
	s.mu.Unlock()
	if hold != nil {
		return s.holdStop(*hold, in)
	}
	if quality != nil {
		return s.blockStopForQuality(*quality, msg.Seq)
	}
	route := "Stop"
	if canBlock && len(unmet) > 0 && blocks < s.Cfg.Levels.MaxStopBlocks && !in.StopHookActive {
		route = "StopBlock"
	}
	nudge, user := s.takePendingFor(route, in.Ack)
	if canBlock && len(unmet) > 0 && blocks < s.Cfg.Levels.MaxStopBlocks && !in.StopHookActive {
		s.mu.Lock()
		s.stopBlocks++
		sig := detect.Signal{Detector: "S5", Rule: "s5.stop_unmet", Confidence: 1, Level: detect.L1, Evidence: []int64{msg.Seq},
			Facts: map[string]any{"unmet": unmet, "count": len(unmet), "blocks": s.stopBlocks}}
		sigs := s.eng.Emit(msg, []detect.Signal{sig})
		var reason string
		for _, v := range sigs {
			s.blocks++
			s.persistVerdict(v)
			s.recordActionPhase(v, "agent", true, "stop")
			s.noteIntervention(in.Ack, v.ID)
			reason = intervene.Agent(v, s.msgContext(), "prescription")
		}
		if stopEscalated {
			s.escalations++
			reason = s.pick(escalationNote, escalationNoteEnglish) + "\n" + reason
		}
		s.mu.Unlock()
		if nudge != "" {
			reason = nudge + "\n\n" + reason
		}
		s.mu.Lock()
		s.holdReason = strings.TrimSpace(reason)
		s.mu.Unlock()
		s.storeSnapshot()
		return hookOut(map[string]any{"decision": "block", "reason": reason})
	}
	out := map[string]any{}
	if len(unmet) > 0 && (!canBlock || blocks >= s.Cfg.Levels.MaxStopBlocks) {
		s.mu.Lock()
		met, total := s.criteria()
		s.mu.Unlock()
		user = strings.TrimSpace(user + fmt.Sprintf(s.pick("\nAI가 끝났다고 했지만 완료 조건 %d개 중 %d개가 실패한 상태입니다.", "\nThe AI said it was finished, but %[2]d of %[1]d completion criteria are failing."), total, total-met))
	}
	s.mu.Lock()
	if line := s.statusLine(); line != "" && line != s.impact.lastStatus && s.caps.UserMessage && s.Cfg.Rollout.Mode != "shadow" {
		s.impact.lastStatus = line
		// the record's state, next to whatever the answer said about it
		user = strings.TrimSpace(user + "\n" + line)
	}
	notice := s.stopNotice
	if s.stopNotice != "" {
		if s.caps.UserMessage {
			user = strings.TrimSpace(user + "\n" + notice)
		} else {
			// These hosts have no user-message field in their Stop response.
			// Use the existing user-configured notification channel instead.
			s.notifier.Send(s.pick("삼천포", "samcheonpo"), notice)
		}
		s.stopNotice = ""
	}
	s.mu.Unlock()
	if user != "" {
		out["systemMessage"] = user
	}
	if notice != "" && s.Agent == "deepagents" {
		out["completion_notice"] = notice
	}
	s.storeSnapshot()
	return hookOut(out)
}

// onUsage records cumulative token usage reported per message by a plugin.
// A message's usage belongs to the calls it issued (those seen since the
// previous message); a message without calls becomes a message event. Only
// the increase since the last report is added.
func (s *Session) onUsage(in HookInput) {
	if in.Usage == nil || in.MessageID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.parser.Session.Model == "" && in.Model != "" {
		s.parser.Session.Model = in.Model
		if s.db != nil {
			s.recordStorageError(s.db.UpsertLive(s.ID, s.Agent, s.Root, s.Transcript, in.Model))
		}
	}
	cur := event.Usage{In: in.Usage.In, Out: in.Usage.Out, CacheRead: in.Usage.CacheRead, CacheWrite: in.Usage.CacheWrite, Model: in.Model}
	targets, known := s.usageTargets[in.MessageID]
	if !known {
		targets = s.sinceTokens
		s.sinceTokens = nil
		if len(targets) == 0 {
			ev := &event.Event{Kind: event.KindMessage, TS: time.Now(), Summary: "message", Basis: "live", Priced: true}
			s.parser.AddEvent(ev)
			s.eng.Observe(ev)
			s.persistEvent(ev)
			targets = []*event.Event{ev}
		}
		s.usageTargets[in.MessageID] = targets
	}
	prev := s.usageSeen[in.MessageID]
	d := event.Usage{In: cur.In - prev.In, Out: cur.Out - prev.Out, CacheRead: cur.CacheRead - prev.CacheRead, CacheWrite: cur.CacheWrite - prev.CacheWrite, Model: cur.Model}
	s.usageSeen[in.MessageID] = cur
	if d.Total() == 0 {
		return
	}
	n := int64(len(targets))
	for i, ev := range targets {
		x := event.Usage{In: d.In / n, Out: d.Out / n, CacheRead: d.CacheRead / n, CacheWrite: d.CacheWrite / n, Model: d.Model}
		if i == 0 {
			x.In += d.In % n
			x.Out += d.Out % n
			x.CacheRead += d.CacheRead % n
			x.CacheWrite += d.CacheWrite % n
		}
		before := ev.CostMicroKRW
		ev.Usage.Add(x)
		if ev.Usage.Model == "" {
			ev.Usage.Model = d.Model
		}
		ev.CostMicroKRW, ev.Priced = s.prices.MicroKRW(ev.Usage, ev.TS)
		s.eng.AddCost(ev, ev.CostMicroKRW-before)
		if s.db != nil {
			s.recordStorageError(s.db.UpdateLiveCost(s.ID, ev))
		}
	}
	s.checkJob()
}
