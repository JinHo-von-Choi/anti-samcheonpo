// Package event defines the agent-neutral event model that every adapter
// produces and every detector consumes.
package event

import (
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/verification"
	"time"
)

// Kind is the coarse type of an event.
type Kind string

const (
	KindTool         Kind = "tool"
	KindMessage      Kind = "message"
	KindCompact      Kind = "compact"
	KindPrompt       Kind = "prompt"
	KindStop         Kind = "stop"
	KindSessionStart Kind = "session_start"
	KindSessionEnd   Kind = "session_end"
	KindError        Kind = "error"
)

// Normalized tool names.
const (
	ToolShell  = "shell"
	ToolRead   = "read"
	ToolWrite  = "write"
	ToolEdit   = "edit"
	ToolSearch = "search"
	ToolWeb    = "web"
	ToolTodo   = "todo"
	ToolTask   = "task"
	ToolOther  = "other"
)

// Category is the ledger classification of an event's cost.
type Category string

const (
	CatProduce Category = "produce" // 생산
	CatVerify  Category = "verify"  // 검증
	CatExplore Category = "explore" // 탐색
	CatRepair  Category = "repair"  // 수리
	CatRevert  Category = "revert"  // 되돌림
	CatPlan    Category = "plan"    // 계획
	CatWatch   Category = "watch"   // 감시
)

// Usage is the token usage attributed to one event.
type Usage struct {
	In         int64 `json:"in"`
	Out        int64 `json:"out"`
	CacheRead  int64 `json:"cache_read"`
	CacheWrite int64 `json:"cache_write"`
	// CacheWrite1h is the part of CacheWrite written with the 1-hour TTL.
	CacheWrite1h int64  `json:"cache_write_1h,omitempty"`
	Model        string `json:"model,omitempty"`
}

// Total returns all tokens.
func (u Usage) Total() int64 { return u.In + u.Out + u.CacheRead + u.CacheWrite }

// Add accumulates usage. Mixed priced models must never use the first rate.
func (u *Usage) Add(o Usage) {
	if u.Total() > 0 && o.Total() > 0 && u.Model != o.Model {
		u.Model = "<mixed>"
	} else if u.Total() == 0 {
		u.Model = o.Model
	}
	u.In += o.In
	u.Out += o.Out
	u.CacheRead += o.CacheRead
	u.CacheWrite += o.CacheWrite
	u.CacheWrite1h += o.CacheWrite1h
}

// StopObservation binds a genuine Stop hook to the text its rules saw
// without storing the user's request or the assistant's reply.
type StopObservation struct {
	RequestHash    string `json:"request_hash"`
	AnswerHash     string `json:"answer_hash"`
	StatusQuestion bool   `json:"status_question,omitempty"`
	OutcomeGated   *bool  `json:"outcome_gated,omitempty"`
}

type ResultObservation struct {
	Source  string `json:"source"`
	DelayMS int64  `json:"delay_ms,omitempty"`
}

// Event is one normalized occurrence in an agent session.
type Event struct {
	Verification       *verification.Observation `json:"verification,omitempty"`
	Execution          *Execution                `json:"execution,omitempty"`
	ResearchSources    []ResearchSource          `json:"research_sources,omitempty"`
	ActionFP           string                    `json:"action_fp,omitempty"`
	ResearchLinks      []ResearchLink            `json:"research_links,omitempty"`
	ResultObserved     bool                      `json:"result_observed,omitempty"`
	ResultObservation  *ResultObservation        `json:"result_observation,omitempty"`
	ObservedStop       bool                      `json:"observed_stop,omitempty"`
	StopObservation    *StopObservation          `json:"stop_observation,omitempty"`
	RequirementChanges []RequirementChange       `json:"requirement_changes,omitempty"`
	PromptOrigin       string                    `json:"prompt_origin,omitempty"`
	ObservationFP      string                    `json:"observation_fp,omitempty"`
	Requirements       []RequirementProgress     `json:"requirements,omitempty"`
	Decisions          []Decision                `json:"decisions,omitempty"`
	WorkProgress       WorkProgress              `json:"work_progress,omitempty"`
	BehaviorSelection  string                    `json:"behavior_selection,omitempty"`
	BehaviorContext    string                    `json:"behavior_context,omitempty"`
	BehaviorTarget     string                    `json:"behavior_target,omitempty"`
	BehaviorResult     string                    `json:"behavior_result,omitempty"`
	// Reliability contains harness observations, never model self-reports.
	Reliability *Reliability `json:"reliability,omitempty"`
	SessionID   string       `json:"session_id"`
	Seq         int64        `json:"seq"`
	TS          time.Time    `json:"ts"`
	Kind        Kind         `json:"kind"`
	Tool        string       `json:"tool,omitempty"`
	RawTool     string       `json:"raw_tool,omitempty"`
	CallID      string       `json:"call_id,omitempty"`
	Cmd         string       `json:"-"` // raw command, never stored
	CmdNorm     string       `json:"cmd_norm,omitempty"`
	CmdFP       string       `json:"cmd_fp,omitempty"`
	// ExecFP identifies the execution for repeat decisions (fp.ExecFP);
	// ExecCertain is false when the shell text hides what would run.
	ExecFP      string `json:"exec_fp,omitempty"`
	ExecCertain bool   `json:"exec_certain,omitempty"`
	// TimeoutMS is the run limit the agent stated for a shell call (0: none);
	// Background marks a shell call started without waiting for its end.
	TimeoutMS  int64 `json:"timeout_ms,omitempty"`
	Background bool  `json:"background,omitempty"`
	// OriginSeq is the background start a completion event finishes: the
	// shell call keeps its own event and its final result arrives later as
	// a new event in arrival order.
	OriginSeq int64 `json:"origin_seq,omitempty"`
	// DurationMS is the observed wall time of a tool call (0: unknown).
	DurationMS  int64             `json:"duration_ms,omitempty"`
	Dir         string            `json:"dir,omitempty"`
	Paths       []string          `json:"paths,omitempty"`
	WriteHashes map[string]string `json:"write_hashes,omitempty"`
	// Edits carry old/new string hashes for edit events whose prior state is unknown.
	Edits        []EditRef      `json:"edits,omitempty"`
	AddedLines   map[string]int `json:"added_lines,omitempty"`
	RemovedLines map[string]int `json:"removed_lines,omitempty"`
	Deleted      []string       `json:"deleted,omitempty"`
	Created      []string       `json:"created,omitempty"` // files that did not exist before this write
	// Bucket is the receipt bucket after hindsight reclassification:
	// progress | explore | waste | other. Symptom names the waste detector.
	Bucket       string   `json:"bucket,omitempty"`
	Symptom      string   `json:"symptom,omitempty"`
	Estimated    bool     `json:"estimated,omitempty"` // cost flagged by an estimate-only verdict (확인 필요)
	WSBefore     string   `json:"ws_before,omitempty"`
	WSAfter      string   `json:"ws_after,omitempty"`
	ExitCode     *int     `json:"exit_code,omitempty"`
	IsError      bool     `json:"is_error,omitempty"`
	ErrFPs       []string `json:"err_fps,omitempty"`
	FailedTests  []string `json:"failed_tests,omitempty"`
	ResultFP     string   `json:"result_fp,omitempty"`
	Usage        Usage    `json:"usage"`
	CostMicroKRW int64    `json:"cost_micro_krw"`
	Priced       bool     `json:"priced"`
	Category     Category `json:"category,omitempty"`
	ShellClass   string   `json:"shell_class,omitempty"`
	Mutating     bool     `json:"mutating,omitempty"`
	Unknown      bool     `json:"unknown,omitempty"`
	Basis        string   `json:"basis,omitempty"` // live | hindsight
	Forced       bool     `json:"forced,omitempty"`
	Parent       bool     `json:"parent,omitempty"` // event came from a subagent transcript
	Summary      string   `json:"summary,omitempty"`
	// Purpose is a subagent call's kind and task description, used to tell
	// a repeated review from a different one.
	Purpose string `json:"purpose,omitempty"`
	// Todos is the to-do list a TodoWrite call set, read from a transcript.
	// It is kept in memory for a replay and not stored.
	Todos     []Todo `json:"-"`
	SourceRef string `json:"source_ref,omitempty"`
	// Text is transient analysis input (assistant message text, prompt text,
	// tool output excerpt). It is never written to the ledger.
	Text string `json:"-"`
	// Patch is transient (added lines of a write/edit), used by S5 rules.
	Patch []PatchFile `json:"-"`
	// ShellWrites and ShellPatches are transient: the files a shell command
	// names as written, and the patch files it applies, as written in the
	// command (relative to Dir or absolute, possibly glob patterns).
	ShellWrites           []string          `json:"-"`
	ShellPatches          []string          `json:"-"`
	ShellChangeCandidates []string          `json:"shell_change_candidates,omitempty"`
	ShellChangeReason     string            `json:"shell_change_reason,omitempty"`
	ShellBefore           map[string]string `json:"-"`
	// PublishBody is transient: the text of the files a publishing command
	// reads its message from, read once before the command ran (nil: not
	// read yet). The command may delete the file once it is done with it.
	PublishBody *string `json:"-"`
	// PublishUnread counts the message files that could not be read.
	PublishUnread int `json:"-"`
}

// Execution records process completion independently of tool transport output.
type Execution struct {
	FailureType  string    `json:"failure_type,omitempty"`
	Interrupted  bool      `json:"interrupted,omitempty"`
	State        string    `json:"state"`
	ExitSource   string    `json:"exit_source,omitempty"`
	ProcessID    string    `json:"process_id,omitempty"`
	CallID       string    `json:"call_id,omitempty"`
	ObservedAt   time.Time `json:"observed_at,omitempty"`
	SourceDigest string    `json:"source_digest,omitempty"`
}

type RequirementChange struct {
	RequirementID string `json:"requirement_id"`
	Kind          string `json:"kind"`
	PathHash      string `json:"path_hash"`
}

// EditRef records an edit when the prior file content is unknown.
type EditRef struct {
	Path    string `json:"path"`
	OldHash string `json:"old_hash"`
	NewHash string `json:"new_hash"`
}

// PatchFile is a transient view of what a write changed in one file.
type PatchFile struct {
	Path    string
	Added   []string
	Removed []string
	Deleted bool
}

// Session is a parsed agent session.
type Session struct {
	// Observation closure is separate from a confirmed agent SessionEnd and
	// stays outside the legacy canonical seal and public session payload.
	ObservationClosedAt    time.Time `json:"-"`
	ObservationCloseReason string    `json:"-"`
	// Optional v2 task association; omitted from legacy v1 canonical rows.
	TaskID       string    `json:"task_id,omitempty"`
	TaskRevision uint64    `json:"task_revision,omitempty"`
	ID           string    `json:"id"`
	Agent        string    `json:"agent"`
	Model        string    `json:"model"`
	ProjectPath  string    `json:"project_path"`
	StartedAt    time.Time `json:"started_at"`
	EndedAt      time.Time `json:"ended_at"`
	Mode         string    `json:"mode"` // live | audit
	SourcePath   string    `json:"source_path"`
	SourceHash   string    `json:"source_hash"`
	FirstPrompt  string    `json:"-"`
	Events       []*Event  `json:"-"`
	// Parse quality, used for format-change detection.
	ToolUses       int  `json:"tool_uses"`
	ToolUsesPaired int  `json:"tool_uses_paired"`
	UsageLines     int  `json:"usage_lines"`
	UsageParsed    int  `json:"usage_parsed"`
	FormatFailed   bool `json:"format_failed"`
	// Subscription quota information when the record carries it.
	QuotaUsedPct    float64 `json:"quota_used_pct,omitempty"`
	QuotaKnown      bool    `json:"quota_known,omitempty"`
	QuotaWindowMin  int     `json:"quota_window_min,omitempty"`
	ReportedCostUSD float64 `json:"reported_cost_usd,omitempty"`
}

type ResearchSource struct {
	ReferenceHash string `json:"reference_hash"`
	HostHash      string `json:"host_hash,omitempty"`
}

// ResearchLink records an observed citation, never verification of the claim.
type ResearchLink struct {
	Claim      int64  `json:"claim"`
	SourceHash string `json:"source_hash"`
	Evidence   int64  `json:"evidence"`
	Kind       string `json:"kind"`
	Meaning    string `json:"meaning"`
}

// Todo is one entry of an agent's to-do list.
type Todo struct {
	Text string
	Done bool
}
