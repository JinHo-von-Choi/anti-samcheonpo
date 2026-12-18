// Package live implements the real-time harness: the daemon, per-session
// state, hook handling, workspace fingerprints and the checkpoint runner.
package live

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/adapter"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/adapter/claude"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/adapter/codex"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/adapter/mcode"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/alignment"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/analyze"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/assessment"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/classify"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/config"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/contract"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/cost"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/detect"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/fp"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/intent"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/intervene"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/judge"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/lang"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/ledger"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/notify"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/patch"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/policy"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/procgroup"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/procscan"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/receipt"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/recovery"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/rulepack"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/rules"
)

// Session is the live state of one agent session.
type Session struct {
	nativeParent                  string
	archivedRequirements          []alignment.Requirement
	hostVersion                   string
	actionDelivery                map[string]actionDelivery
	alignmentGraph                *alignment.Graph
	ledgerPath                    string
	linkedSummary                 *assessment.LinkedSummary
	linkedPending                 map[string]linkedTrigger
	linkedGeneration              uint64
	linkedUnavailable, linkedBusy bool
	candidatePackState            string
	blocks                        int
	linkedAt                      time.Time
	linkedCancel                  context.CancelFunc
	linkedDone                    chan struct{}
	linkedSeen                    map[string]bool
	linkedScope                   string
	assessmentCache               *hudAssessmentCache
	// lateDecisions holds delivery decisions for events not observed yet
	lateDecisions map[int64][]event.Decision
	// lastRequestSeq and requestSeqs mark user requests; scoldings are the
	// requests that scolded the agent; userPrompts counts the requests.
	lastRequestSeq int64
	requestSeqs    []int64
	scoldings      []scolding
	userPrompts    int
	// book holds the deliverables the user asked for or forbade;
	// lastRequestText is the latest request, kept in memory only;
	// outcomeHeld are the outcome verdicts that already held a turn end.
	book            alignment.Book
	lastRequestText string
	// lastUnfinishedVerify is the last check whose result never arrived:
	// a call flushed without a post-tool hook, or a background run closed
	// without its result. The event itself no longer says it was a check.
	lastUnfinishedVerify int64
	outcomeHeld          []string
	// passes are the last passes of each check; corrections are the
	// project's candidate and approved correction rules.
	passes      map[string]passMark
	corrections []ledger.CorrectionRow
	// correctionRepeats counts corrections the user gave again
	correctionRepeats int
	// jobID names the scheduled job of the session; jobMedian and jobRuns
	// are its baseline; jobNoticed and jobStop are what the run triggered.
	jobID      string
	jobMedian  int64
	jobRuns    int
	jobNoticed bool
	jobStop    *detect.Signal
	// languageHeld is the request whose English answer was sent back
	languageHeld int64
	// statusHeld is the request (userPrompts) whose status answer was sent
	// back once.
	statusHeld int
	// shadowNoted are the marks a recorded-only rule already recorded
	shadowNoted                 map[string]bool
	task                        *intent.Task
	intentRevision              *intent.Revision
	taskLink                    *intent.SessionLink
	recoveries                  []recovery.Attempt
	ID, Agent, Root, Transcript string
	Cfg                         config.Config
	CfgHash                     string
	isolated                    bool

	mu               sync.Mutex
	parser           *claude.Parser
	usage            *claude.UsageTracker
	eng              *detect.Engine
	prices           *cost.Table
	lang             atomic.Value // string: the language of the latest user message
	budgetDeny       atomic.Bool  // the reply being sent is a gate that holds under lost observation
	db               *ledger.DB
	ws               *Workspace
	runner           *Runner
	c                *contract.Contract
	acc              contract.Acceptance
	contractRevision uint64
	temporalStart    time.Time // monotonic measurement; restarts begin a new observation segment
	checkMu          sync.Mutex
	opMu             sync.RWMutex
	finalizeMu       sync.Mutex
	queueMu          sync.Mutex
	queueClosed      bool
	queueRejected    atomic.Uint64
	// judgeLowRisk counts tool calls that were left out of the semantic
	// judge's budget because they carried low risk. It is a report of
	// budget saved, not a count of defects.
	judgeLowRisk atomic.Uint64
	// preLate counts pre-tool decisions that could not finish inside the
	// hook client's deadline; such a block may never have reached the agent.
	preLate       atomic.Uint64
	workerDone    chan struct{}
	storageErr    error
	finalized     bool
	receiptPath   string
	queue         chan *job
	byTool        map[string]*event.Event
	toolHookMu    sync.Mutex
	cursorPre     map[string]json.RawMessage
	cursorPosted  map[string]int
	cursorInputs  map[string]json.RawMessage
	copilotMu     sync.Mutex
	copilotPre    []copilotPending
	copilotPosted map[string]int
	copilotSeq    int
	background    map[string]*backgroundRun // background shell calls by task id, until their result
	host          hostSeen                  // check time and host advice given
	leftoverSeen  map[string]bool           // the leftover processes already told
	trimDone      map[string]int            // documents already sent to the delete-only pass, with the request count
	trimThrough   int64                     // the last event the delete-only pass looked at
	labelHinted   bool                      // the session's user has been shown how to mark a warning
	hostPID       int                       // the agent's own process at the last turn end (0: unknown)
	// hostProc and hostStart name the agent process the session's hooks
	// first ran under, by its ID and start time; 0 when it is not known.
	// The daemon closes the session soon after that process ends.
	hostProc         int
	hostStart        int64
	codexPosted      map[string]bool
	codexRunning     map[string]*event.Event
	codexPolls       map[string]*event.Event
	msgEvents        map[string]*event.Event // message id -> event holding tool-less usage
	caps             adapter.Caps
	judge            judge.Judge
	judging          bool
	drifts           int // consecutive drift judgements
	toolsSinceJudge  int
	cx               *codex.Tracker
	sinceTokens      []*event.Event            // calls since the last usage record (codex, plugins)
	usageTargets     map[string][]*event.Event // plugin message id -> calls its usage belongs to
	mcodeUsageMu     sync.Mutex
	mcodeUsage       *mcode.LiveUsage
	mcodeUsageSeen   map[string]bool
	mcodeSearchAfter time.Time
	mcodeUsageState  string
	usageSeen        map[string]event.Usage          // plugin message id -> usage already attributed
	awaiting         map[string]*event.Event         // pre-tool events still waiting for a result
	flushed          map[string]bool                 // calls closed at a turn boundary without a result
	shell            map[string]bool                 // running shell tool ids
	shellBefore      map[string]map[string]fileState // test files a running shell call writes, before it ran
	baseline         baselineState                   // baseline comparisons of passing checks
	baselineWG       sync.WaitGroup                  // comparisons still running, awaited by the receipt
	pinCheck         struct {
		accepted time.Time
		gen      uint64
		at       time.Time
		drift    string // first fixed file found changed ("" none)
	}
	pending       []string // nudges waiting for the next hook response
	pendingDraft  string   // latest draft awaiting capability confirmation
	anchorDue     bool     // a compaction happened; the next readable response repeats the contract anchor
	userMsg       []string // user messages waiting (systemMessage)
	stopBlocks    int
	heldStops     map[string]bool // evidence keys a stop hold already answered
	stopHolds     int             // holds since the work last changed
	stopHoldWrite int64           // the production write those holds answered
	stopPassOnce  bool            // the user let the next held turn end through
	// tamperedAfterHold is set when a test-weakening verdict came after a
	// hold of the same work: holding again pushes toward more of it.
	tamperedAfterHold bool
	// revertAsked is set when the latest request asks for an undo or a
	// removal; computed from the message, which is not kept.
	revertAsked bool
	// todos is the latest to-do list the agent set, during request
	// todoRequest.
	// stopJudged are the turn-end rules judged at the last turn end;
	// demoted are those the user then contradicted, told no more this
	// session.
	stopJudged map[string]bool
	demoted    map[string]bool
	// demotionNote tells the user once which rules the project's replies
	// turned to recorded only.
	demotionNote []string
	todos        []todoItem
	todoRequest  int
	stopNotice   string         // why a held turn end was let through, for the user
	holdReason   string         // the last stop hold reason, until a prompt echoes it
	lastResultAt time.Time      // the latest post-tool result
	preWrites    sync.WaitGroup // pre-tool verdicts stored after the answer
	// advised holds escalation keys (revision, rule, pattern, target) whose
	// advice reached the agent; released holds rules the user marked as false
	// positives. Both drive policy.Escalate.
	advised     map[string]bool
	released    map[string]bool
	escalations int
	// noisyRules are the rules whose reviewed warnings were mostly false
	// positives. They are still delivered: the list marks the verdicts
	// that need the user's attention, it never silences a rule.
	noisyRules  []string
	pendingRule map[string]queuedAdvice // queued agent message -> escalation and output evidence
	// pendingEdits are edits since the last verification; failedEdits are
	// edits that already failed in the current task revision (any session).
	pendingEdits      []pendingEdit
	failedEdits       map[string]ledger.FailedAttempt
	produceSinceCheck int
	lastPrimary       *detect.Signal
	// shapeNote is why this agent's hook payloads stopped matching and the
	// session was dropped to observation, "" while they match.
	shapeNote string
	// observeCause is why this session's capabilities are observe-only
	// for a reason other than payload shape: a version probe that has not
	// returned yet, or a versioned profile that is observe by itself.
	observeCause string
	// ironSeen holds external error-hiding findings already reported, by
	// path, rule and line text, so a finding is reported once.
	ironSeen          map[string]bool
	unresolved        *detect.Signal
	rb                rollbackState
	golden            *patch.GoldenStateManager
	checks            map[string]CheckResult
	firstPrompt       string
	prompts           int
	lastActive        time.Time
	notifier          *notify.Notifier
	hud               *notify.HUDManager
	boundary          actionBoundary
	impact            impactState
	daemon            *Daemon // nil outside a daemon (tests, audit)
	swarmReported     int64   // microKRW already reported to the swarm registry
	closed            bool
	watchCost         int64
	judgeBudget       judge.Budget
	judgeBudgetReason string
	judgeCancel       context.CancelFunc
	// snapshotAt and snapshotEvents record the analysis snapshot that was
	// last written, so a turn that observed nothing new does not write it
	// again.
	snapshotAt     time.Time
	snapshotEvents int
}

type job struct {
	agyResult *HookInput
	agyFailed bool
	ev        *event.Event
	done      chan []detect.Signal
}

func (s *Session) activeAt() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastActive
}

func newSession(id, agent, root, transcript string, db *ledger.DB, prices *cost.Table, caps adapter.Caps) (*Session, error) {
	return openSession(id, agent, root, transcript, db, prices, caps, false)
}

func openSession(id, agent, root, transcript string, db *ledger.DB, prices *cost.Table, caps adapter.Caps, isolated bool) (*Session, error) {
	if id == "" || id == "." || id == ".." || len(id) > 240 || strings.ContainsAny(id, "/\\\x00\r\n") {
		return nil, fmt.Errorf("%s", lang.T("안전하지 않은 세션 ID"))
	}
	var err error
	root, err = filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if db != nil {
		if err := db.CheckSessionAgent(id, agent); err != nil {
			return nil, err
		}
	}
	settingsRoot := root
	if isolated {
		settingsRoot = ""
	}
	cfg, _, err := config.Load(settingsRoot)
	if err != nil {
		return nil, err
	}
	if isolated {
		cfg.Verify.Baseline = "off"
		cfg.IronLaws.Enabled = false
		cfg.Trim.Enabled = false
		cfg.Quality.Critique.Enabled = false
		cfg.Detectors.S3.Judge.Provider = ""
	}
	s := &Session{ID: id, Agent: agent, Root: root, Transcript: transcript, Cfg: cfg, CfgHash: config.Hash(cfg), isolated: isolated, db: db, prices: prices, caps: caps,
		byTool: map[string]*event.Event{}, msgEvents: map[string]*event.Event{}, usageTargets: map[string][]*event.Event{}, usageSeen: map[string]event.Usage{}, awaiting: map[string]*event.Event{}, flushed: map[string]bool{}, shell: map[string]bool{}, checks: map[string]CheckResult{}, advised: map[string]bool{}, failedEdits: map[string]ledger.FailedAttempt{}, pendingRule: map[string]queuedAdvice{}, released: map[string]bool{}, heldStops: map[string]bool{}, queue: make(chan *job, eventQueueSize), workerDone: make(chan struct{}), lastActive: time.Now()}
	s.applyOverrides()
	s.parser = claude.NewParser(transcript)
	s.parser.Session.ID = id
	s.parser.Session.Agent = agent
	s.parser.Session.Mode = "live"
	s.parser.SetRoot(root)
	if transcript != "" {
		switch agent {
		case "cursor", "mcode":
			// These hosts use a native format rather than the Claude stream.
		case "codex":
			s.cx = codex.NewTracker(transcript)
			s.parser.Session.Model = s.cx.Model
		default:
			s.usage = claude.NewUsageTracker(transcript)
			// resumed sessions: start at the current end; earlier usage belongs to earlier runs
			if st, err := os.Stat(transcript); err == nil {
				s.usage.Offset = st.Size()
			}
		}
	}
	s.ws = newWorkspace(root, !isolated)
	if !isolated {
		s.runner = &Runner{Root: root, WS: s.ws, Timeout: time.Duration(cfg.Checkpoint.TimeoutSec) * time.Second, Busy: s.shellBusy, Contended: s.heavyBusy, Hold: s.holdCheckpoint}
	}
	s.loadContract()
	s.loadDemotions()
	if err := s.restoreIntent(); err != nil {
		s.ws.Close()
		return nil, err
	}
	if err := s.restoreJudgeBudget(); err != nil {
		s.ws.Close()
		return nil, err
	}
	if db != nil {
		gap, err := db.ObservationGap(agent, id)
		if err != nil {
			s.ws.Close()
			return nil, err
		}
		s.queueRejected.Store(gap)
		s.recoveries, err = db.Recoveries(agent, id)
		if err != nil {
			s.ws.Close()
			return nil, err
		}
		for _, a := range s.recoveries {
			if a.Revision > s.contractRevision {
				s.contractRevision = a.Revision
			}
		}
		s.censorRecoveries("session_restarted_before_effect_observation")
	}
	s.eng = detect.NewEngine(cfg, s.engineContract(), s.acc.State == contract.StateAccepted, "live", root, id, "")
	s.eng.DisableWorkspaceReads = isolated
	if !isolated {
		s.eng.Tracked = TrackedLookup(root)
	}
	if f := vocabBaselineFor(s.Agent); f != nil {
		s.eng.VocabBaseline = f
	}
	s.applyPins()
	s.loadCandidatePack()
	s.eng.FirstPrompt = s.firstPrompt
	if err := s.restoreRequests(); err != nil {
		s.ws.Close()
		return nil, err
	}
	s.refreshLanguage()
	if err := s.restoreHistory(); err != nil {
		s.ws.Close()
		return nil, err
	}
	s.restoreLinkedSeen()
	if db != nil {
		if err := db.UpsertLive(id, agent, root, transcript, s.parser.Session.Model); err != nil {
			s.ws.Close()
			return nil, err
		}
	}
	if db != nil {
		s.ledgerPath, _ = db.FilePath()
	}
	s.notifier = notify.New(cfg)
	s.hud = notify.NewHUDManager()
	if jc := cfg.Detectors.S3.Judge; jc.Provider != "" && (cfg.Privacy.ExternalJudge || isLocal(jc.BaseURL)) {
		if j, err := judge.New(judge.Config{Provider: jc.Provider, Model: jc.Model, BaseURL: jc.BaseURL, APIKeyEnv: jc.APIKeyEnv, LocalOnly: !cfg.Privacy.ExternalJudge}); err == nil {
			s.judge = j
		}
	}
	// Watch records unavailability for reliability evidence. It must not
	// enqueue an intervention during observation-only session startup.
	// A failed watch is kept, not discarded: the workspace records the
	// state, and the session reports it so that "available" never hides a
	// blind monitor.
	if isolated {
		s.ws.markWatchUnavailable("isolated_agent_workspace")
	} else {
		_ = s.ws.Watch(4000)
		go func() {
			ctx, cancel := withTimeout(60 * time.Second)
			defer cancel()
			_, _ = s.ws.Compute(ctx)
		}()
	}
	go s.worker()
	return s, nil
}

// watchState reports how much filesystem observation this session keeps.
// A state other than ok means the workspace fingerprint cannot be trusted
// to describe the whole tree, so anything derived from it is unknown
// rather than clean.
func (s *Session) watchState() string {
	if s.ws == nil {
		return WatchStateOK
	}
	return s.ws.WatchState()
}

// watchReason returns the controlled reason code for a lost watch.
func (s *Session) watchReason() string {
	if s.ws == nil {
		return ""
	}
	return s.ws.WatchReason()
}

func (s *Session) applyOverrides() {
	if s.db == nil {
		return
	}
	if s.Cfg.Detectors.Overrides == nil {
		s.Cfg.Detectors.Overrides = map[string]int{}
	}
	for _, rule := range []string{"s1.identical_rerun", "s2.stuck_error", "s4.read_only_streak"} {
		s.Cfg.Detectors.Overrides[rule] = OverrideSteps(s.db, s.Root, rule, time.Now())
	}
	judged, err := s.db.Judged(time.Now().Add(-judgedWindow))
	if err != nil {
		s.recordStorageError(err)
		return
	}
	// A rule whose reviewed warnings were mostly false positives is not
	// muted. Muting a rule is how an agent gets to break it unheard: the
	// judgments describe one project's wording, not the rule itself, and a
	// muted core pattern is a pattern the agent may break with nothing
	// said. The list is kept so the verdicts that need the user's attention
	// stay visible.
	s.noisyRules = OverBudget(judged)
}

// A rule whose reviewed warnings were mostly false positives is reported:
// at least judgedMin judgments in judgedWindow, fewer than half confirmed.
const (
	judgedWindow = 90 * 24 * time.Hour
	judgedMin    = 5
)

// OverBudget lists the rules whose judged precision is under one half.
//
// The list is a report, not a mute. The rules it names are still delivered:
// a rule the user judged false too often is still a rule the agent may
// break, and a rule that stops being heard is a rule that stops being
// checked. A rule that must never be silenced is never in the list: an
// accepted guardrail, and a core malicious pattern.
func OverBudget(judged map[string][2]int) []string {
	var out []string
	for rule, n := range judged {
		tp, fp := n[0], n[1]
		if tp+fp >= judgedMin && tp < fp && !policy.ExplicitGuardrail(rule) && !detect.IsHardBlock(rule) {
			out = append(out, rule)
		}
	}
	slices.Sort(out)
	return out
}

// OverrideSteps converts false-positive feedback into threshold steps: one
// step per 3 records, at most 2 steps (the 2x cap is applied by the engine),
// minus one step per 14 days without a new false positive.
func OverrideSteps(db *ledger.DB, project, rule string, now time.Time) int {
	n := db.FalsePositives(project, rule, time.Time{})
	steps := n / 3
	if steps > 2 {
		steps = 2
	}
	last := db.LastFalsePositive(project, rule)
	if !last.IsZero() {
		steps -= int(now.Sub(last).Hours() / (24 * 14))
	}
	if steps < 0 {
		steps = 0
	}
	return steps
}

func (s *Session) loadContract() {
	c, raw, err := contract.Load(s.Root)
	if s.storageErr != nil && s.acc.RequestedGoal != "" {
		// A failed revocation write must not reload the old on-disk approval.
		s.setContract(c, s.acc)
		return
	}
	if err != nil {
		s.setContract(nil, contract.Acceptance{State: contract.StateDraft})
		return
	}
	s.setContract(c, s.withPinDrift(contract.CurrentState(s.Root, c, raw)))
}

// pinCheckEvery bounds how often fixed test files are hashed again when the
// workspace watcher reports no change.
const pinCheckEvery = 5 * time.Second

// withPinDrift marks an accepted contract stale when a test file fixed at
// acceptance changed without passing through a hook (an edit while the
// daemon was down, another tool), or a collection file appeared next to
// one. The files are hashed again only after the workspace changed.
func (s *Session) withPinDrift(a contract.Acceptance) contract.Acceptance {
	if s.isolated && (len(a.Pins) > 0 || len(a.PinDirs) > 0) {
		a.State = contract.StateStale
		return a
	}
	if a.State != contract.StateAccepted || (len(a.Pins) == 0 && len(a.PinDirs) == 0) {
		return a
	}
	var gen uint64
	if s.ws != nil {
		gen = s.ws.Generation()
	}
	pc := &s.pinCheck
	if !pc.at.IsZero() && pc.accepted.Equal(a.AcceptedAt) && pc.gen == gen && time.Since(pc.at) < pinCheckEvery {
		if pc.drift != "" {
			a.State = contract.StateStale
		}
		return a
	}
	pc.accepted, pc.gen, pc.at, pc.drift = a.AcceptedAt, gen, time.Now(), ""
	if d := contract.PinDrift(s.Root, a); len(d) > 0 {
		pc.drift = d[0]
		a.State = contract.StateStale
	}
	return a
}

// setContract updates all contract consumers under s.mu (or before startup).
func (s *Session) setContract(c *contract.Contract, acc contract.Acceptance) {
	old, _ := json.Marshal(s.c)
	next, _ := json.Marshal(c)
	if string(old) != string(next) || s.acc.State != acc.State || !s.acc.AcceptedAt.Equal(acc.AcceptedAt) {
		s.censorRecoveries("intent_revision_changed")
		s.alignmentGraph = nil
		s.linkedSummary = nil
		s.linkedPending = nil
		s.linkedGeneration++
		if s.linkedCancel != nil {
			s.linkedCancel()
		}
		s.contractRevision++
		s.checks = map[string]CheckResult{}
		s.produceSinceCheck = 0
		s.pendingDraft = ""
		s.drifts = 0
		s.temporalStart = time.Now()
		if s.eng != nil {
			s.eng.ResetReliability()
			s.eng.ResetContractSuiteRuns()
		}
	}
	s.c, s.acc = c, acc
	accepted := c != nil && acc.State == contract.StateAccepted
	if s.runner != nil {
		authority := ""
		if accepted {
			authority = contract.AuthorityDigest(c)
		}
		s.runner.SetAuthority(authority)
	}
	if s.eng != nil {
		s.eng.Contract, s.eng.Accepted = s.engineContract(), accepted
		s.applyPins()
		s.eng.ScopeChanged()
	}
	if s.ws != nil {
		var scope []string
		if accepted {
			scope = c.Scope.Allow
		}
		s.ws.SetScope(scope)
	}
}

// applyPins gives the engine the test files fixed by the accepted contract;
// called with s.mu held (or before startup).
func (s *Session) applyPins() {
	s.eng.Pinned, s.eng.PinDirs = nil, nil
	if s.c == nil || s.acc.State != contract.StateAccepted {
		return
	}
	if len(s.acc.Pins) > 0 {
		s.eng.Pinned = make(map[string]bool, len(s.acc.Pins))
		for _, p := range s.acc.Pins {
			s.eng.Pinned[p.Path] = true
		}
	}
	if len(s.acc.PinDirs) > 0 {
		s.eng.PinDirs = make(map[string]bool, len(s.acc.PinDirs))
		for _, d := range s.acc.PinDirs {
			s.eng.PinDirs[d] = true
		}
	}
}

// engineContract returns the contract the detectors may use: only an
// accepted contract defines scope and budget.
func (s *Session) engineContract() *contract.Contract {
	if s.acc.State == contract.StateAccepted {
		return s.c
	}
	return nil
}

func (s *Session) shellBusy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.shell) > 0
}

// worker processes events in order, refreshing the workspace fingerprint
// before each one so detector input is exact.
func (s *Session) worker() {
	defer close(s.workerDone)
	var savedGap uint64
	for j := range s.queue {
		ev := j.ev
		s.mu.Lock()
		if j.agyResult != nil {
			j.done <- s.resolveAgyResult(ev, *j.agyResult, j.agyFailed)
			s.mu.Unlock()
			continue
		}
		tool := ev.Kind == event.KindTool
		before := ev.ShellBefore
		reason := ev.ShellChangeReason
		resultKnown := shellResultKnown(ev)
		s.mu.Unlock()
		var after string
		if tool && !s.isolated {
			if cur, fresh := s.ws.Current(); fresh {
				after = cur
			} else {
				ctx, cancel := withTimeout(60 * time.Second)
				if h, err := s.ws.Compute(ctx); err == nil {
					after = h
				}
				cancel()
			}
		}
		changed, reason := s.shellCandidateChanges(before, reason, resultKnown)
		s.mu.Lock()
		if ev.ResultObservation == nil || ev.ResultObservation.Source != "transcript_missing" {
			ev.ShellBefore = nil
			ev.ShellChangeCandidates, ev.ShellChangeReason = changed, reason
			s.noteShellChanges(ev)
		}
		if n := s.queueRejected.Load(); n > savedGap && s.db != nil {
			err := s.db.SaveObservationGap(s.Agent, s.ID, n)
			s.recordStorageError(err)
			if err == nil {
				savedGap = n
			}
		}
		if tool {
			if after != "" {
				ev.WSAfter = after
			}
			if ev.WSBefore == "" {
				// the call did not change files (verification, exploration)
				if !(ev.Category == event.CatProduce || ev.Mutating || ev.Unknown) {
					ev.WSBefore = ev.WSAfter
				}
			}
		}
		sigs := s.observeSafe(ev)
		s.mu.Unlock()
		j.done <- sigs
	}
}

// observeSafe is observe that survives a panic in one session: the event
// is counted as unprocessed, which marks the observation incomplete (no
// intervention, "확인 불가"), and the daemon keeps serving other sessions.
// Called with s.mu held.
func (s *Session) observeSafe(ev *event.Event) (sigs []detect.Signal) {
	defer func() {
		if r := recover(); r != nil {
			s.queueRejected.Add(1)
			fmt.Fprintf(os.Stderr, lang.T("samcheonpo: 세션 %s 사건 처리 중 오류: %v\n"), s.ID, r)
			sigs = nil
		}
	}()
	return s.observe(ev)
}

func (s *Session) observe(ev *event.Event) []detect.Signal {
	// A previous pass is not current progress after an observed mutation.
	// The runner retains keyed evidence and may revalidate/reuse it at the next
	// checkpoint when the declared inputs really are unchanged.
	if ev.Kind == event.KindTool && (ev.Mutating || ev.Unknown || ev.Category == event.CatProduce || (ev.WSBefore != "" && ev.WSAfter != "" && ev.WSBefore != ev.WSAfter)) {
		s.checks = map[string]CheckResult{}
	}
	s.observeReliability(ev)
	if ev.Usage.Total() > 0 {
		ev.CostMicroKRW, ev.Priced = s.prices.MicroKRW(ev.Usage, ev.TS)
	} else {
		ev.Priced = true
	}
	lastProgress := s.eng.St.LastProgress
	sigs := s.eng.Observe(ev)
	s.observeOutcome(ev)
	s.observeVerification(ev)
	s.notePass(ev)
	s.checkJob()
	if s.Agent == "codex" {
		s.trackCodexProcess(ev)
	}
	s.annotateRequirements(ev)
	sigs = append(sigs, s.groundedClaimSignals(ev)...)
	if s.eng.St.LastProgress != lastProgress && s.eng.St.LastProgress == ev.Seq && detect.ExecutedVerify(ev) && ev.ExitCode != nil && *ev.ExitCode == 0 {
		s.snapshotProgress(ev.Seq, ev.CmdNorm)
	}
	if s.usage == nil && ev.Kind == event.KindTool && ev.Tool != "checkpoint" {
		// agents without a Claude transcript report usage after the calls
		s.sinceTokens = append(s.sinceTokens, ev)
	}
	s.persistEvent(ev)
	s.takeLateDecisions(ev)
	s.trackOutcomes(ev)
	s.trackAttempts(ev)
	s.deliver(sigs)
	s.scheduleLinked(ev)
	if !s.closed && s.queueRejected.Load() == 0 && s.judge != nil {
		// The semantic judge is the most expensive thing the monitor does.
		// It is spent on behavior that can do damage: a shell command, a
		// credential, a commit, or a claim about the result. A session that
		// only reads is judged by the deterministic detectors, which cost
		// nothing.
		risky := ev.Kind == event.KindTool && policy.WorthJudgment(ev)
		claim := ev.Kind == event.KindMessage && judge.ClaimSummary(ev.Text) != ""
		if ev.Kind == event.KindTool && !risky {
			s.judgeLowRisk.Add(1)
		}
		if risky || claim {
			s.toolsSinceJudge++
			if (s.toolsSinceJudge >= max(1, s.Cfg.Detectors.S3.JudgeEveryEvents) || claim) && !s.judging {
				s.toolsSinceJudge = 0
				s.judging = true
				go s.runJudge()
			}
		}
	}
	if !s.closed && s.Cfg.Rollout.Mode != "shadow" && ev.Category == event.CatProduce && s.Cfg.IronLaws.Enabled && ev.Kind == event.KindTool {
		snapshots := s.captureIronLaws(ev)
		go s.ironLawsCheck(ev, snapshots)
	}
	if ev.Category == event.CatProduce {
		s.produceSinceCheck++
		if !s.closed && s.Cfg.Rollout.Mode != "shadow" && s.produceSinceCheck >= 5 && s.acc.State == contract.StateAccepted {
			s.produceSinceCheck = 0
			go s.checkpoint(true)
		}
	}
	return sigs
}

// withLabelHint adds, to the first message a user gets in a session, how to
// mark the warning wrong.
func (s *Session) withLabelHint(msg string, v detect.Signal) string {
	if s.labelHinted {
		return msg
	}
	s.labelHinted = true
	command := "samcheonpo cmd keep wrong"
	if s.Agent == "claude" {
		command = "/samcheonpo:keep wrong"
	}
	return fmt.Sprintf(s.pick("%s\n판정 #%d이 틀렸으면 `%s`로 표시할 수 있습니다.", "%s\nIf verdict #%d is wrong, mark it with `%s`."), msg, v.Seq, command)
}

// deliver turns combined signals into pending agent nudges, user messages,
// notifications and ledger rows.
func (s *Session) deliver(sigs []detect.Signal) {
	for i := range sigs {
		s.locateMetaLines(&sigs[i])
		v := sigs[i]
		if strings.HasPrefix(v.Rule, "s1.") {
			// Clone before enrichment: engine-owned facts must stay immutable.
			facts := make(map[string]any, len(v.Facts)+2)
			for key, value := range v.Facts {
				facts[key] = value
			}
			plan := s.verificationCandidates()
			facts["verification_plan"] = plan
			facts["verification_hint"] = verificationHint(plan)
			v.Facts = facts
		}
		if v.Rule == "s8.forced_no_progress" {
			// tell the user how to stop the auto-continue tool that is running
			for _, f := range rules.Current().AutoContinueFiles {
				if _, err := os.Stat(filepath.Join(s.Root, f.Path)); err == nil {
					v.Facts["stop_hint"] = f.Stop
				}
			}
		}
		s.persistVerdict(v)
		if s.stopHolds > 0 && slices.Contains(tamperRules, v.Rule) {
			s.tamperedAfterHold = true
		}
		if v.Suppressed {
			s.recordDecision(v, "cooldown")
		}
		if !v.Primary || v.Level == detect.L0 || v.Suppressed {
			continue
		}
		if slices.Contains(s.noisyRules, v.Rule) {
			// the user judged this rule's warnings mostly false. The rule is
			// still delivered: the judgment is kept visible next to the
			// verdict instead of being used to mute the rule.
			s.recordDecision(v, "low_judged_precision")
		}
		cp := v
		if (s.Cfg.Rollout.Mode == "shadow" || slices.Contains(s.Cfg.Rollout.ShadowRules, v.Rule) || s.demoted[v.Rule] || rulepack.IsLearned(v.Rule) && !slices.Contains(s.Cfg.Rollout.RecommendRules, v.Rule)) && !policy.ExplicitGuardrail(v.Rule) {
			if !policy.AdviceOnly(v.Rule) {
				s.lastPrimary = &cp
			}
			s.recordDecision(v, "shadow")
			s.record(v, "shadow")
			continue
		}
		if s.repeatedAcrossSessions(v) {
			s.recordDecision(v, "repeated_across_sessions")
			s.record(v, "shadow")
			continue
		}
		s.lastPrimary = &cp
		ctx := s.msgContext()
		if v.Level >= detect.L2 {
			s.unresolved = &cp
		}
		attempt, prescription, refused := s.proposeRecovery(v)
		if refused != "" {
			s.recordDecision(v, refused)
			continue
		}
		if !policy.FactOnly(v.Arm) {
			if hint, ok := v.Facts["verification_hint"].(string); ok && hint != "" {
				prescription += "\n" + hint
			}
		}
		channel := "agent"
		if attempt.Route == "user" {
			channel = "user"
		}
		switch {
		case v.Level == detect.L1:
			m := armMessage(v, intervene.Agent(v, ctx, "fact"), attempt, prescription)
			if attempt.Route == "user" {
				s.userMsg = append(s.userMsg, s.withLabelHint(m, v))
			} else {
				s.pending = append(s.pending, m)
				s.pendingRule[m] = queuedAdvice{rule: v.Rule, key: s.adviceKey(v), verdict: v.ID}
			}
			s.record(v, channel)
		case v.Level >= detect.L2:
			if attempt.Route == "advice" {
				m := armMessage(v, intervene.Agent(v, ctx, "fact"), attempt, prescription)
				s.pending = append(s.pending, m)
				s.pendingRule[m] = queuedAdvice{rule: v.Rule, key: s.adviceKey(v), verdict: v.ID}
			}
			um := intervene.User(v, ctx)
			if attempt.Route == "user" {
				um = armMessage(v, um, attempt, prescription)
			}
			s.userMsg = append(s.userMsg, s.withLabelHint(um, v))
			s.notifier.Send(s.pick("삼천포", "samcheonpo"), firstLine(um))
			s.record(v, channel)
		}
	}
	s.broadcastHUD()
}

// adviceKey is called with s.mu held. It scopes advice to the current intent
// revision, the rule, its detected pattern and its target.
func (s *Session) adviceKey(v detect.Signal) string {
	var revision uint64
	if s.intentRevision != nil {
		revision = s.intentRevision.Number
	}
	kind, _ := v.Facts["kind"].(string)
	// target names what the rule judges when the command text varies for
	// the same thing (each release has a new tag, each runner a new name)
	target, _ := v.Facts["target"].(string)
	if target == "" {
		target, _ = v.Facts["path"].(string)
	}
	if target == "" {
		target, _ = v.Facts["cmd"].(string)
	}
	if target == "" {
		target, _ = v.Facts["target_hash"].(string)
	}
	return policy.EscalationKey(revision, v.Rule, kind, target)
}

// routeFor is called with s.mu held. It applies the launch stage, then
// escalates advice the agent already received for the same key when the rule
// may block in the current contract state.
func (s *Session) routeFor(v detect.Signal) (route string, escalated bool) {
	if v.Estimate && !policy.ExplicitGuardrail(v.Rule) {
		if s.Cfg.Rollout.Mode == "shadow" || slices.Contains(s.Cfg.Rollout.ShadowRules, v.Rule) {
			return "observe", false
		}
		return "advice", false
	}
	if detect.IsHardBlock(v.Rule) && !v.Estimate {
		// A core malicious pattern stops the call whatever the rollout stage
		// says. These rules are not under evaluation: the change they judge
		// is the work itself, and the next step builds on it unnoticed.
		return "block", false
	}
	base := policy.RolloutRoute(s.Cfg.Rollout.Mode, v.Rule, s.Cfg.Rollout.ValidatedRules)
	if slices.Contains(s.Cfg.Rollout.ShadowRules, v.Rule) && !policy.ExplicitGuardrail(v.Rule) {
		return "observe", false
	}
	kind, _ := v.Facts["kind"].(string)
	advised := s.advised[s.adviceKey(v)] && policy.Escalable(v.Rule, kind, s.acc.State == contract.StateAccepted)
	route = policy.Escalate(base, advised, s.released[s.adviceKey(v)], s.escalations, s.Cfg.Rollout.EscalateMaxBlocks)
	return route, route == "block" && base != "block"
}

// escalationNote explains an escalated block to the agent and the user.
const escalationNote = "[삼천포] 같은 문제에 대한 권고가 이미 전달됐는데 반복되어 이번에는 막았다. 잘못된 판정이면 사용자가 /samcheonpo:keep normal로 해제할 수 있다."

const escalationNoteEnglish = "[samcheonpo] Advice on this same problem was already delivered and it repeated, so it was blocked this time. If the verdict is wrong, the user can release it with /samcheonpo:keep normal."

// eventQueueSize holds the events of a long stall in the ledger writer: a
// lost event makes the session's receipt incomplete for good.
var eventQueueSize = 4096

// pick returns the text for the session's language.
func (s *Session) pick(ko, en string) string {
	if s.language() == lang.English {
		return en
	}
	return ko
}

// language is the language of the session's messages: the configured one, or
// the one the user last wrote in.
func (s *Session) language() string {
	if l, ok := s.lang.Load().(string); ok {
		return l
	}
	if l := s.fixedLanguage(); l != "" {
		return l
	}
	return lang.System()
}

const maxLocateBytes = 2 << 20

// locateMetaLines adds the file line to each candidate sentence, so the
// agent can go straight to it. A file that moved on or is too large keeps
// the candidate without a line.
func (s *Session) locateMetaLines(v *detect.Signal) {
	if s.isolated {
		return
	}
	hits, ok := v.Facts["hits"].([]detect.MetaHit)
	if v.Rule != detect.RuleArtifactMeta || !ok {
		return
	}
	files := map[string][]string{}
	lineOf := func(path, sentence string) int {
		lines, seen := files[path]
		if !seen {
			full := path
			if !filepath.IsAbs(full) {
				full = filepath.Join(s.Root, path)
			}
			if st, err := os.Stat(full); err == nil && st.Size() <= maxLocateBytes {
				if b, err := os.ReadFile(full); err == nil {
					lines = strings.Split(string(b), "\n")
				}
			}
			files[path] = lines
		}
		probe := strings.TrimSuffix(sentence, "…")
		for i, l := range lines {
			if strings.Contains(l, probe) {
				return i + 1
			}
		}
		return 0
	}
	facts := make(map[string]any, len(v.Facts))
	for k, x := range v.Facts {
		facts[k] = x
	}
	facts["candidates"] = detect.MetaCandidates(hits, lineOf)
	v.Facts = facts
}

// fixedLanguage is the language named by the environment or the settings.
func (s *Session) fixedLanguage() string {
	if l := lang.Fixed(os.Getenv("SAMCHEONPO_LANGUAGE")); l != "" {
		return l
	}
	return lang.Fixed(s.Cfg.Language)
}

// refreshLanguage records the language of the latest user message that shows
// one. Called with s.mu held.
func (s *Session) refreshLanguage() {
	if s.fixedLanguage() != "" {
		return
	}
	for i := len(s.eng.Requests) - 1; i >= 0; i-- {
		if l := lang.Detect(s.eng.Requests[i]); l != "" {
			s.lang.Store(l)
			return
		}
	}
	if l := lang.Detect(s.eng.FirstPrompt); l != "" {
		s.lang.Store(l)
	}
}

// amountContext carries what is needed to render amounts and messages.
func (s *Session) amountContext() intervene.Context {
	c := intervene.Context{Lang: s.language(), Currency: strings.ToUpper(s.Cfg.Currency)}
	if s.prices != nil {
		c.USDKRW = s.prices.Rate(time.Now())
	}
	return c
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func (s *Session) msgContext() intervene.Context {
	st := s.eng.St
	c := s.amountContext()
	c.IdleMicro, c.TotalMicro = st.TotalMicro-st.ProgressMark, st.TotalMicro
	tokens, unpriced, _, idleTokens := s.measuredUsage()
	c.UsageUnknown = tokens == 0
	c.UnitTokens = unpriced > 0
	c.TotalTokens, c.IdleTokens = tokens, idleTokens
	if s.c != nil {
		c.Goal = s.c.Goal
		c.Scope = strings.Join(s.c.Scope.Allow, ", ")
	} else {
		c.Goal = s.requestGoal()
	}
	if amounts := intent.InferOutput(s.eng.RequestText()).AmountText(); amounts != "" && c.Goal != "" {
		c.Goal += s.pick(" (요청한 양: ", " (requested amount: ") + intervene.FactText(s.language(), amounts) + ")"
	}
	c.Handoff = filepath.Join(contract.Dir(s.Root), "handoff")
	return c
}

// requestGoal names the work without a contract: the latest request, and
// how many earlier requests of the same task are still part of it.
func (s *Session) requestGoal() string {
	latest := s.eng.LatestRequest()
	if strings.TrimSpace(latest) == "" {
		return ""
	}
	goal := s.pick("최신 요청(", "the latest request (") + trunc(latest, 60) + ")"
	if n := len(s.eng.Requests); n > 0 {
		goal += fmt.Sprintf(s.pick(" 외 이전 요청 %d개", " and %d earlier requests"), n)
	}
	return goal
}

func trunc(s string, n int) string {
	r := []rune(strings.ReplaceAll(s, "\n", " "))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}

func (s *Session) record(v detect.Signal, channel string) {
	phase := "tool_result"
	if completionRule(v.Rule) || v.Rule == "s8.leftover_process" {
		phase = "stop"
	}
	s.recordActionPhase(v, channel, false, phase)
}

// recordBlock records an intervention that stopped the tool call before it
// ran. The action is recorded explicitly, because the agent channel also
// carries a delivered advice.
func (s *Session) recordBlock(v detect.Signal) {
	s.recordActionPhase(v, "agent", true, "before_tool")
}

func (s *Session) recordAction(v detect.Signal, channel string, blocked bool) {
	s.recordActionPhase(v, channel, blocked, "tool_result")
}
func (s *Session) recordActionPhase(v detect.Signal, channel string, blocked bool, phase string) {
	if s.db != nil {
		s.recordStorageError(s.db.RecordInterventionDetailed(v, s.ID, channel, blocked, s.interventionMetadata(v, channel, blocked, phase)))
		if receipt, ok := s.actionDelivery[v.ID]; ok {
			s.recordStorageError(s.db.MarkInterventionOutput(s.ID, v.ID, false, receipt.emittedAt))
			if !receipt.printedAt.IsZero() {
				s.recordStorageError(s.db.MarkInterventionOutput(s.ID, v.ID, true, receipt.printedAt))
			}
		}
	}
}

func (s *Session) persistEvent(ev *event.Event) {
	if ev.SourceRef == "" {
		kind := "observed-event:"
		if ev.CallID != "" {
			kind = "observed-call:"
		}
		ev.SourceRef = kind + fp.Hash(s.Agent, s.ID, ev.CallID, fmt.Sprint(ev.Seq))
	} else if !strings.HasPrefix(ev.SourceRef, "observed-call:") && !strings.HasPrefix(ev.SourceRef, "observed-event:") && !strings.HasPrefix(ev.SourceRef, "source-hash:") {
		ev.SourceRef = "source-hash:" + fp.Hash(ev.SourceRef)
	}

	if s.db == nil {
		return
	}
	if err := s.db.UpsertLive(s.ID, s.Agent, s.Root, s.Transcript, s.parser.Session.Model); err != nil {
		s.recordStorageError(err)
		return
	}
	s.recordStorageError(s.db.InsertLiveEvent(s.ID, ev))
}

func (s *Session) persistVerdict(v detect.Signal) {
	if s.db == nil {
		return
	}
	ctx := s.msgContext()
	s.recordStorageError(s.db.InsertLiveVerdict(s.ID, v, intervene.User(v, ctx), intervene.Agent(v, ctx, "prescription")))
}

// recordStorageError is called with s.mu held; retain the first lost write.
func (s *Session) recordStorageError(err error) {
	if err != nil && s.storageErr == nil {
		s.storageErr = fmt.Errorf(lang.T("기록 저장 실패: %w"), err)
		s.userMsg = append(s.userMsg, s.pick("삼천포 기록 저장에 실패했습니다. 진척과 영수증이 불완전할 수 있습니다.", "samcheonpo could not save its records. Progress and receipts may be incomplete."))
	}
}

// enqueue sends an event to the worker and waits up to wait for its signals.
func (s *Session) enqueue(ev *event.Event, wait time.Duration) {
	j := &job{ev: ev, done: make(chan []detect.Signal, 1)}
	s.enqueueJob(j, wait)
}

func (s *Session) enqueueJob(j *job, wait time.Duration) {
	s.queueMu.Lock()
	if s.queueClosed {
		s.queueMu.Unlock()
		return
	}
	select {
	case s.queue <- j:
	default:
		// Never hold a hook (or finalization) behind a saturated worker.
		// An incomplete observation stream cannot produce a valid receipt.
		s.queueRejected.Add(1)
		s.queueMu.Unlock()
		return
	}
	s.queueMu.Unlock()
	if wait <= 0 {
		return
	}
	select {
	case <-j.done:
	case <-time.After(wait):
	}
}

// resolveAgyResult enriches an already observed call without recounting usage
// or treating a late pass as fresh verification. Called by the worker.
func (s *Session) resolveAgyResult(ev *event.Event, in HookInput, failure bool) []detect.Signal {
	if ev.ResultObservation == nil || ev.ResultObservation.Source != "transcript_missing" || ev.SourceRef == "" {
		return nil
	}
	s.parser.HookToolResult(ev.CallID, in.ToolResponse, failure, in.Error)
	ev.ResultObservation = in.ResultObservation
	if ev.Tool == event.ToolShell && ev.WSAfter != "" {
		if after, fresh := s.ws.Current(); fresh && after == ev.WSAfter {
			ev.ShellChangeCandidates, ev.ShellChangeReason = s.shellCandidateChanges(ev.ShellBefore, ev.ShellChangeReason, shellResultKnown(ev))
			s.noteShellChanges(ev)
		} else if len(ev.ShellBefore) != 0 {
			ev.ShellChangeReason = "shell_write_result_unverified"
		}
	}
	ev.ShellBefore = nil
	s.observeVerification(ev)
	sigs := s.eng.ObserveResolvedFailure(ev)
	s.persistEvent(ev)
	s.deliver(sigs)
	return sigs
}

// takePending returns and clears queued agent nudges and user messages.
func (s *Session) takePendingFor(hook string, ack *ackSlot) (string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	canInject := hook == "PreToolUse" && s.caps.InjectPre || hook == "PostToolUse" && s.caps.InjectPost || hook == "UserPromptSubmit" && s.caps.PromptInject || hook == "StopBlock" && s.caps.BlockStop
	var a, u string
	if s.Cfg.Rollout.Mode == "shadow" {
		s.pending = nil
		s.pendingDraft = ""
		clear(s.pendingRule)
		s.anchorDue = false
		return "", ""
	}
	if canInject {
		if anchor := s.takeAnchor(true); anchor != "" {
			s.pending = append([]string{anchor}, s.pending...)
		}
		for _, m := range s.pending {
			if advice, ok := s.pendingRule[m]; ok {
				s.noteAdvice(ack, advice.key)
				s.noteIntervention(ack, advice.verdict)
			}
		}
		clear(s.pendingRule)
		a = strings.Join(s.pending, "\n\n")
		if s.pendingDraft != "" {
			a = strings.TrimSpace(s.pendingDraft + "\n\n" + a)
			s.pendingDraft = ""
		}
		s.pending = nil
	}
	if s.caps.UserMessage {
		for _, id := range s.impact.noticeIDs {
			s.noteIntervention(ack, id)
		}
		s.impact.noticeIDs = nil
		u = strings.Join(s.userMsg, "\n\n")
		s.userMsg = nil
	}
	return a, u
}

// pollUsage attributes newly written transcript usage to events.
func (s *Session) pollUsage() {
	s.pollUsageMode(false)
}

func (s *Session) pollUsageMode(final bool) {
	if s.Agent == "mcode" {
		s.pollMcodeUsage(final)
		return
	}
	if s.cx != nil {
		s.pollCodexMode(final)
		return
	}
	if s.usage == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed && !final {
		return
	}
	ups, err := s.usage.Poll()
	if err != nil || len(ups) == 0 {
		return
	}
	for _, u := range ups {
		ev := s.byTool[u.ToolUseID]
		if ev == nil && u.ToolUseID == "" {
			ev = s.msgEvents[u.MessageID]
		}
		if ev == nil {
			// usage of a message without tool calls, or of a call not seen by hooks
			ev = &event.Event{Kind: event.KindMessage, TS: time.Now(), Summary: "message", Basis: "live"}
			s.parser.AddEvent(ev)
			ev.Usage = u.Delta
			ev.CostMicroKRW, ev.Priced = s.prices.MicroKRW(u.Delta, ev.TS)
			if u.ToolUseID == "" {
				s.msgEvents[u.MessageID] = ev
			}
			sigs := s.eng.Observe(ev)
			s.persistEvent(ev)
			s.deliver(sigs)
			continue
		}
		before := ev.CostMicroKRW
		ev.Usage.Add(u.Delta)
		ev.CostMicroKRW, ev.Priced = s.prices.MicroKRW(ev.Usage, ev.TS)
		s.eng.AddCost(ev, ev.CostMicroKRW-before)
		if s.db != nil {
			s.recordStorageError(s.db.UpdateLiveCost(s.ID, ev))
		}
	}
}

// checkpoint runs contract checks and updates progress.
func (s *Session) checkpoint(mid bool) []CheckResult {
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	s.mu.Lock()
	if s.closed || s.queueRejected.Load() > 0 || s.currentBoundary() != freeAction || s.impact.waiting() {
		s.mu.Unlock()
		return nil
	}
	s.loadContract()
	c := s.c
	revision := s.contractRevision
	taskID, intentRevision := s.evidenceIdentity()
	accepted := s.acc.State == contract.StateAccepted
	side := map[string]bool{}
	for _, id := range s.acc.SideEffect {
		side[id] = true
	}
	s.mu.Unlock()
	if c == nil || !accepted {
		return nil
	}
	if s.runner == nil {
		var skipped []CheckResult
		for _, check := range c.MachineChecks() {
			skipped = append(skipped, CheckResult{ID: check.ID, Command: check.Check, Skipped: "run this check from the isolated agent account"})
		}
		return skipped
	}
	var runnable []contract.Check
	var held []CheckResult
	for _, check := range c.MachineChecks() {
		if len(classify.Effects(check.Check)) > 0 || userOnlyCommand(check.Check) {
			held = append(held, CheckResult{ID: check.ID, Command: check.Check, Skipped: "consequential action cannot run as an automatic check"})
			continue
		}
		runnable = append(runnable, check)
	}
	res := append(s.runner.RunTaskRevision(runnable, mid, side, taskID, intentRevision, s.ID), held...)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadContract()
	currentTask, currentRevision := s.evidenceIdentity()
	if s.closed || s.queueRejected.Load() > 0 || revision != s.contractRevision || currentTask != taskID || currentRevision != intentRevision {
		for i := range res {
			res[i].Pass = false
			res[i].Skipped = lang.T("검사 중 계약이나 관측 상태가 바뀌어 결과를 적용하지 않았다")
		}
		return res
	}
	met, total, reused := 0, 0, 0
	newly := false
	for _, r := range res {
		s.recordReliabilityCheck(r)
		if r.Evidence != nil && s.task != nil && s.db != nil {
			s.recordStorageError(s.db.SaveEvidence(*r.Evidence))
		}
		if r.Reused {
			reused++
		}
		if r.Skipped != "" {
			delete(s.checks, r.ID)
			total++
			continue
		}
		total++
		if r.SideEffect {
			s.acc.SideEffect = append(s.acc.SideEffect, r.ID)
			s.recordStorageError(contract.SaveAcceptance(s.Root, s.acc))
		}
		prev, had := s.checks[r.ID]
		s.checks[r.ID] = r
		if r.Pass && !r.SideEffect {
			met++
			if !had || !prev.Pass {
				newly = true
				// shown to the user only; the agent hears about reusable
				// evidence right before it would run the same check again
				if r.Evidence != nil {
					s.userMsg = append(s.userMsg, fmt.Sprintf(s.pick("삼천포: 완료 조건 `%s`이(가) 통과했습니다(근거 %s). 관련 코드와 환경이 바뀌지 않으면 같은 검사를 다시 돌릴 필요가 없습니다.", "samcheonpo: completion criterion `%s` passed (evidence %s). The same check does not need to run again unless the related code or environment changes."), r.Command, r.Evidence.ID))
				} else {
					s.userMsg = append(s.userMsg, fmt.Sprintf(s.pick("삼천포: 완료 조건 `%s`이(가) 통과했습니다.", "samcheonpo: completion criterion `%s` passed."), r.Command))
				}
			}
		}
	}
	ev := &event.Event{Kind: event.KindTool, Tool: "checkpoint", RawTool: "samcheonpo.checkpoint", TS: time.Now(), Category: event.CatWatch, Basis: "live",
		Summary: fmt.Sprintf(lang.T("checkpoint %d/%d (재사용 %d)"), met, total, reused), Priced: true}
	s.parser.AddEvent(ev)
	s.eng.ObserveWatch(ev)
	s.persistEvent(ev)
	if newly {
		s.eng.CheckpointProgress(ev)
		s.snapshotProgress(ev.Seq, ev.Summary)
	}
	if s.db != nil {
		s.recordStorageError(s.db.InsertProgress(s.ID, ev.Seq, met, total, res))
	}
	s.broadcastHUD()
	return res
}

// criteria returns met/total from the last checkpoint results.
func (s *Session) criteria() (int, int) {
	if s.c == nil || s.acc.State != contract.StateAccepted {
		return 0, 0
	}
	if s.queueRejected.Load() > 0 {
		return 0, len(s.c.Done)
	}
	met := 0
	checks := s.c.MachineChecks()
	for _, c := range checks {
		if r, ok := s.checks[c.ID]; ok && r.Pass && !r.SideEffect {
			met++
		}
	}
	// Manual criteria remain unconfirmed; machine checks never satisfy them.
	return met, len(s.c.Done)
}

// Statusline renders the status line.
func (s *Session) Statusline() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.hudState()
	return "[" + h.StatusText + "] " + h.Summary
}

// stateLabel condenses the session into one of four states a non-developer
// can act on. "순조로움" needs progress evidence: the absence of warnings is
// never shown as health, and incomplete observation is shown as unknown.
func (s *Session) stateLabel(met, total int) string {
	st := s.eng.St
	if s.queueRejected.Load() > 0 || s.storageErr != nil || s.preLate.Load() > 0 {
		return s.pick("확인 불가", "unknown")
	}
	if s.unresolved != nil {
		return s.pick("지금 끼어드세요", "step in now")
	}
	if p := s.lastPrimary; p != nil && p.Seq > st.LastProgress {
		if p.Level >= detect.L2 {
			return s.pick("지금 끼어드세요", "step in now")
		}
		return s.pick("지켜보는 중", "watching")
	}
	if met > 0 || (total == 0 && len(st.ProgressSeqs) > 0) {
		return s.pick("순조로움", "on track")
	}
	return s.pick("지켜보는 중", "watching")
}

// measuredUsage is called under s.mu and never mistakes unobserved usage for
// a free session. One pass also avoids the old nested waste lookup.
func (s *Session) measuredUsage() (tokens, unpriced, waste, idleTokens int64) {
	return s.eng.St.UsageSummary()
}

// Finalize performs hindsight reclassification, saves the ledger and writes
// the receipt file (SessionEnd).
func (s *Session) Finalize() (string, error) {
	return s.finalize(ledger.ObservationSessionEnd)
}

// CloseObservation saves the observed activity without inventing an agent end.
func (s *Session) CloseObservation() (string, error) {
	return s.finalize(ledger.ObservationDaemonShutdown)
}

// ReapObservation saves the observed activity of a session that went silent.
//
// The agent is not declared ended. The observation stops because the session
// held on to the host without saying anything, and the record says so.
func (s *Session) ReapObservation() (string, error) {
	return s.finalize(ledger.ObservationIdleTimeout)
}

// CloseExited ends the observation of a session whose agent process ended
// without a SessionEnd: a headless run that exits, a terminal closed.
func (s *Session) CloseExited() (string, error) {
	return s.finalize(ledger.ObservationHostExited)
}

// hostGone reports a session whose agent process is known and has ended.
// Called with s.mu held.
func (s *Session) hostGone() bool {
	return s.hostProc > 0 && procscan.Gone(s.hostProc, s.hostStart)
}

// analyzeSession computes the analysis of the session so far.
//
// The caller must hold s.mu and checkMu. The result carries the conditions
// that bound what it can claim: a lost file watch and a learned rule pack
// that could not be used. They sit outside the seal, because the seal
// covers the events and their totals, not how complete the observation of
// those events was.
//
// A snapshot classifies copies of the events and leaves the session's own
// events alone; the final analysis classifies them in place. The two must
// not be mixed. The reclassification writes the bucket and the category
// back onto the events, so classifying the same event twice would classify
// it from a category the first pass had already changed.
func (s *Session) analyzeSession(snapshot bool) *analyze.Result {
	sess := s.parser.Session
	sess.Mode = "live"
	if sess.StartedAt.IsZero() && len(st0(s)) > 0 {
		sess.StartedAt = st0(s)[0].TS
	}
	sess.FirstPrompt = s.firstPrompt
	var res *analyze.Result
	if snapshot {
		res = analyze.Snapshot(sess, s.eng, s.CfgHash, s.prices.Version)
	} else {
		res = analyze.Finalize(sess, s.eng, s.CfgHash, s.prices.Version)
	}
	res.Observation = analyze.Observation{WatchState: s.watchState(), WatchReason: s.watchReason(),
		CandidatePack: s.candidatePackState, UsageState: s.mcodeUsageState}
	res.Blocked = s.blocks
	if met, total := s.criteria(); total > 0 {
		res.Criteria.Met, res.Criteria.Total = met, total
		if met > 0 {
			res.Grade = analyze.GradeVerified
		}
	}
	if s.c != nil && s.acc.State == contract.StateAccepted {
		res.ContractHash = s.c.ChecksHash()
	}
	return res
}

// snapshotInterval throttles how often the analysis snapshot is written.
//
// The snapshot exists so that a daemon that dies does not take the analysis
// with it. Writing it on every turn would cost more than it returns on a
// long session, so it is written at most once a minute. A minute of
// observation is the price of that saving.
const snapshotInterval = time.Minute

// saveSnapshot stores the analysis of the session so far.
//
// The receipt is issued when the session ends. If the daemon dies before
// that, the analysis is already stored, and a receipt can be issued from it
// without running the analysis again.
//
// The snapshot never closes the observation. A session that is still being
// observed stays open, and an open session gets no receipt.
func (s *Session) saveSnapshot() error {
	if s.db == nil || s.eng == nil {
		return nil
	}
	// finalizeMu keeps the snapshot away from the final analysis: both
	// write the same rows, and the final one must win.
	s.finalizeMu.Lock()
	defer s.finalizeMu.Unlock()
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	events := len(s.eng.St.Events)
	if !s.snapshotAt.IsZero() {
		// Nothing new was observed, so the stored snapshot still says it.
		if events == s.snapshotEvents {
			return nil
		}
		// A turn that observed a little is not worth a full rewrite.
		if time.Since(s.snapshotAt) < snapshotInterval {
			return nil
		}
	}
	res := s.analyzeSession(true)
	if err := analyze.CheckInvariant(res.Session, res.Totals); err != nil {
		return err
	}
	if _, err := s.db.SaveSnapshot(res); err != nil {
		return err
	}
	s.snapshotAt = time.Now()
	s.snapshotEvents = events
	return nil
}

// storeSnapshot writes the analysis snapshot of the session.
//
// The snapshot is a safety net, not the receipt: it exists so that a daemon
// that dies does not take the analysis with it. A failure to write it is
// logged and nothing more, because a failed safety net must not cost the
// session its receipt.
func (s *Session) storeSnapshot() {
	if err := s.saveSnapshot(); err != nil {
		fmt.Fprintf(os.Stderr, lang.T("samcheonpo: 세션 %s 분석 스냅샷 저장 실패: %v\n"), s.ID, err)
	}
}

func (s *Session) finalize(reason string) (string, error) {
	// The observation lock comes first. A hook that is already running holds
	// it for reading, and the final analysis must wait for that hook. Taking
	// the finalization lock first would let a hook that is storing a
	// snapshot wait for a finalization that is waiting for the hook.
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.preWrites.Wait() // pre-tool verdicts answered before they were stored
	if s.daemon != nil {
		s.daemon.heavy.releaseSession(s.heavyKey(), s.ID)
		s.daemon.resources.release(s.ID, "")
	}
	s.finalizeMu.Lock()
	defer s.finalizeMu.Unlock()
	s.mu.Lock()
	if s.finalized {
		p := s.receiptPath
		s.mu.Unlock()
		return p, nil
	}
	s.closed = true
	if s.linkedCancel != nil {
		s.linkedCancel()
	}
	linkedDone := s.linkedDone
	judgeWasPending := s.judgeBudget.Pending
	if judgeWasPending {
		if s.judgeCancel != nil {
			s.judgeCancel()
		}
		s.judgeBudget.Settle(0, false)
		s.judgeBudgetReason = lang.T("판정 중 세션 종료: 비용 미확인, 추가 호출 중단")
		s.recordStorageError(s.saveJudgeBudget())
	}
	s.mu.Unlock()
	s.queueMu.Lock()
	if !s.queueClosed {
		s.queueClosed = true
		close(s.queue)
	}
	s.queueMu.Unlock()
	<-s.workerDone
	if linkedDone != nil {
		<-linkedDone
	}
	// Attribute the final transcript delta only after queued calls are known.
	s.pollUsageMode(true)
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	s.ws.Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	censorReason := "session_ended_before_effect_observation"
	if reason != ledger.ObservationSessionEnd {
		censorReason = "observation_closed_before_effect_observation"
	}
	s.censorRecoveries(censorReason)
	if judgeWasPending {
		s.recordUnfinishedJudge()
	}
	if s.storageErr != nil {
		return "", s.storageErr
	}
	if n := s.queueRejected.Load(); n > 0 {
		if s.db != nil {
			if err := s.db.SaveObservationGap(s.Agent, s.ID, n); err != nil {
				return "", fmt.Errorf(lang.T("관측 누락 기록 저장 실패: %w"), err)
			}
		}
		return "", fmt.Errorf(lang.T("관측 큐 포화로 %d건을 처리하지 못해 완전한 영수증을 발행할 수 없습니다"), n)
	}
	sess := s.parser.Session
	sess.ObservationClosedAt = time.Now()
	sess.ObservationCloseReason = reason
	sess.EndedAt = time.Time{}
	if reason == ledger.ObservationSessionEnd {
		sess.EndedAt = sess.ObservationClosedAt
	}
	res := s.analyzeSession(false)
	if s.db == nil {
		s.finalized = true
		return "", nil
	}
	outcome := s.settleReproaches(res.Verdicts, s.eng.St.Events)
	if err := analyze.CheckInvariant(sess, res.Totals); err != nil {
		return "", err
	}
	sl, err := s.db.SaveAnalysis(res, 0, 0, nil)
	if err != nil {
		return "", err
	}
	if s.jobID != "" {
		// the analysis rewrites the session row
		s.recordStorageError(s.db.SetJobID(s.ID, s.jobID))
	}
	billing := cost.ObserveSession(sess, s.prices.Version)
	if s.judgeBudget.Unknown {
		billing.UsageComplete = false
		billing.Missing = append(billing.Missing, lang.T("감시 판정 비용 미확인: 예약을 실제 지출이나 무료로 확정하지 않는다"))
	}
	rc := receipt.Build(receipt.Input{Title: receipt.SessionTitle(sess.StartedAt, s.ID, s.Agent), Agent: s.Agent, Totals: res.Totals, Grade: res.Grade,
		Verdicts: res.Verdicts, Seal: &sl, Criteria: [2]int{res.Criteria.Met, res.Criteria.Total}, Billing: billing, Recoveries: s.recoveries,
		Observation: res.Observation, Blocked: res.Blocked, JudgeSkippedLowRisk: int(s.judgeLowRisk.Load()), Tests: s.testSection(), Outcome: outcome})
	dir := filepath.Join(config.Home(), "receipts")
	if err := procgroup.MkdirAllPrivate(dir); err != nil {
		return "", err
	}
	p := filepath.Join(dir, s.ID+".md")
	if err := os.WriteFile(p, []byte(rc.Markdown()), 0o600); err != nil {
		return "", err
	}
	s.finalized, s.receiptPath = true, p
	return p, nil
}

func st0(s *Session) []*event.Event { return s.eng.St.Events }

// handoffDoc writes an L4 handoff document.
func (s *Session) handoffDoc(reason string) string {
	if s.isolated {
		return ""
	}
	dir := filepath.Join(contract.Dir(s.Root), "handoff")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return ""
	}
	st := s.eng.St
	var b strings.Builder
	fmt.Fprintf(&b, s.pick("# 인수인계 %s\n\n", "# Handoff %s\n\n"), time.Now().Format("2006-01-02 15:04"))
	fmt.Fprintf(&b, s.pick("사유: %s\n\n", "Reason: %s\n\n"), reason)
	if s.c != nil {
		fmt.Fprintf(&b, s.pick("## 계약\n\n- 목표: %s\n", "## Contract\n\n- Goal: %s\n"), s.c.Goal)
		for _, d := range s.c.Done {
			state := s.pick("미확인", "unconfirmed")
			if r, ok := s.checks[d.ID]; ok {
				if r.Pass {
					state = s.pick("충족", "met")
				} else {
					state = s.pick("실패", "failed")
				}
			}
			if d.Check != "" {
				fmt.Fprintf(&b, s.pick("- 완료 조건 `%s`: %s\n", "- Completion criterion `%s`: %s\n"), d.Check, state)
			} else {
				fmt.Fprintf(&b, s.pick("- 완료 조건 (사람 확인) %s\n", "- Completion criterion (manual) %s\n"), d.Manual)
			}
		}
	} else if s.firstPrompt != "" {
		fmt.Fprintf(&b, s.pick("## 요청\n\n%s\n", "## Request\n\n%s\n"), trunc(s.firstPrompt, 400))
	}
	b.WriteString(s.pick("\n## 진척 원장 요약\n\n", "\n## Progress ledger summary\n\n"))
	files := map[string]bool{}
	for _, ev := range st.Events {
		if ev.Category == event.CatProduce {
			for _, p := range ev.Paths {
				files[p] = true
			}
		}
	}
	var fl []string
	for f := range files {
		fl = append(fl, f)
	}
	sort.Strings(fl)
	fmt.Fprintf(&b, s.pick("- 바꾼 파일: %s\n", "- Changed files: %s\n"), strings.Join(fl, ", "))
	fmt.Fprintf(&b, s.pick("- 지출: %s, 마지막 진척 이후 %s\n", "- Spend: %s, %s since the last progress\n"), s.amountContext().Amount(cost.Won(st.TotalMicro)), s.amountContext().Amount(cost.Won(st.TotalMicro-st.ProgressMark)))
	b.WriteString(s.pick("\n## 막힌 문제\n\n", "\n## Blockers\n\n"))
	for _, v := range s.eng.Verdicts {
		if v.Primary && v.Level >= detect.L1 {
			fmt.Fprintf(&b, "- %s\n", receipt.Describe(v))
		}
	}
	if st.LastVerifyFailing() {
		b.WriteString(s.pick("- 마지막 검증이 실패한 상태다\n", "- The last verification is failing\n"))
	}
	b.WriteString(s.pick("\n## 다음 세션 첫 지시문\n\n", "\n## First instruction for the next session\n\n"))
	goal := s.eng.RequestText()
	if s.c != nil {
		goal = s.c.Goal
	}
	fmt.Fprintf(&b, s.pick("이전 세션의 인수인계 문서(이 파일)를 읽고 이어서 진행한다. 목표: %s. 위 '막힌 문제'에 적힌 접근은 이미 시도되었다.\n", "Read the previous session's handoff document (this file) and continue. Goal: %s. The approaches under 'Blockers' above have already been tried.\n"), trunc(goal, 300))
	p := filepath.Join(dir, time.Now().Format("20060102-150405")+".md")
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		return ""
	}
	return p
}

// classifyEvent applies first-pass classification with the session options.
func (s *Session) classifyEvent(ev *event.Event) {
	classify.Initial(ev, classify.Options{VerifyCommands: s.Cfg.VerifyCommands})
}

// pollCodex attributes rollout token deltas to the events observed since the
// previous record, like the retrospective Codex parser.
func (s *Session) pollCodex() {
	s.pollCodexMode(false)
}

func (s *Session) pollCodexMode(final bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed && !final {
		return
	}
	deltas, err := s.cx.Poll()
	if err != nil {
		return
	}
	sess := s.parser.Session
	if s.cx.Model != "" {
		sess.Model = s.cx.Model
	}
	// Results can arrive after PostToolUse. Correct the original stored event
	// without observing a second command or retroactively delivering a verdict.
	for _, id := range s.cx.TakeExitChanges() {
		ev := s.byTool[id]
		if ev == nil || ev.Tool != event.ToolShell || ev.CallID != id {
			continue
		}
		if code, ok := s.cx.Exits[id]; ok && (ev.ExitCode == nil || *ev.ExitCode != code || ev.Background || ev.Execution == nil || ev.Execution.ExitSource != "rollout" || ev.Execution.SourceDigest != s.cx.ExitEvidence[id].SourceDigest) {
			s.codexExit(ev)
			s.updateCodexResult(ev)
		}
	}
	sess.QuotaKnown = s.cx.Quota != nil
	sess.QuotaUsedPct, sess.QuotaWindowMin = 0, 0
	if q := s.cx.Quota; q != nil {
		sess.QuotaUsedPct, sess.QuotaWindowMin = q.UsedPct, q.WindowMinutes
	}
	for _, d := range deltas {
		targets := s.sinceTokens
		s.sinceTokens = nil
		if len(targets) == 0 {
			ev := &event.Event{Kind: event.KindMessage, TS: time.Now(), Summary: "message", Basis: "live", Usage: d}
			s.parser.AddEvent(ev)
			ev.CostMicroKRW, ev.Priced = s.prices.MicroKRW(d, ev.TS)
			sigs := s.eng.Observe(ev)
			s.persistEvent(ev)
			s.deliver(sigs)
			continue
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
			ev.CostMicroKRW, ev.Priced = s.prices.MicroKRW(ev.Usage, ev.TS)
			s.eng.AddCost(ev, ev.CostMicroKRW-before)
			if s.db != nil {
				s.recordStorageError(s.db.UpdateLiveCost(s.ID, ev))
			}
		}
	}
}

// codexExit applies explicit rollout metadata. Missing results remain unknown.
func (s *Session) codexExit(ev *event.Event) {
	if ev.Tool != event.ToolShell {
		return
	}
	if s.cx != nil {
		if c, ok := s.cx.Exits[ev.CallID]; ok {
			previous := codexProcessID(ev)
			ev.ExitCode = &c
			ev.IsError = c != 0
			ev.Background = false
			ev.ResultObserved = true
			ev.Execution = &event.Execution{State: "exited", ExitSource: "rollout", CallID: ev.CallID}
			if evidence, ok := s.cx.ExitEvidence[ev.CallID]; ok {
				ev.Execution = &evidence
			}
			s.finishCodexProcess(ev, previous)
		}
	}
	ev.ResultFP = fp.ResultFP(ev.ExitCode, ev.ErrFPs, ev.FailedTests)
}

// isLocal reports whether a judge endpoint is on this machine (no external
// transmission, so privacy.external_judge is not required).
func isLocal(base string) bool {
	return judge.IsLocalEndpoint(base)
}

// runJudge asks the semantic judge about the recent activity (S3).
// The judgement's own cost is a watch event and stops once it would exceed
// the configured share of the session's spend.
func (s *Session) runJudge() {
	defer func() {
		s.mu.Lock()
		s.judging = false
		s.mu.Unlock()
	}()
	s.mu.Lock()
	st := s.eng.St
	cfg := s.Cfg.Detectors.S3
	if s.closed || s.queueRejected.Load() > 0 || strings.TrimSpace(s.firstPrompt) == "" && s.c == nil || st.TotalMicro <= s.watchCost || s.judge == nil {
		s.mu.Unlock()
		return
	}
	if cfg.MaxWatchCostRatio <= 0 || cfg.MaxWatchCostRatio > 1 || math.IsNaN(cfg.MaxWatchCostRatio) || cfg.MaxWatchKRW <= 0 || cfg.MaxWatchKRW > 1000000 || cfg.JudgeTimeoutSec <= 0 || cfg.JudgeTimeoutSec > 60 || cfg.MaxJudgeInputBytes <= 0 || cfg.MaxJudgeInputBytes > 65536 {
		s.judgeBudgetReason = lang.T("판정 예산 설정이 유효하지 않아 호출하지 않았다")
		s.mu.Unlock()
		return
	}
	limit := min(int64(float64(st.TotalMicro-s.watchCost)*cfg.MaxWatchCostRatio), cfg.MaxWatchKRW*1000000)
	in := judge.Input{Goal: s.firstPrompt}
	accepted := s.c != nil && s.acc.State == contract.StateAccepted
	checksHash := ""
	if accepted {
		in.Goal = s.c.Goal
		checksHash = s.c.ChecksHash()
		for _, check := range s.c.Done {
			in.Requirements = append(in.Requirements, check.ID+": "+check.Check+check.Manual)
		}
	}
	graph := s.requirementGraph()
	in.Graph = &graph
	for _, o := range graph.Observations {
		if !slices.Contains(in.EvidenceIDs, o.ID) {
			in.EvidenceIDs = append(in.EvidenceIDs, o.ID)
		}
	}
	revision := s.contractRevision
	inputBytes := len(in.Goal)
	if inputBytes > cfg.MaxJudgeInputBytes {
		s.judgeBudgetReason = lang.T("판정 입력 크기 상한을 넘어 호출하지 않았다")
		s.mu.Unlock()
		return
	}
	for i := len(st.Events) - 1; i >= 0 && len(in.Recent) < 15; i-- {
		if ev := st.Events[i]; ev.Category != event.CatWatch {
			summary := ev.Summary
			if ev.Kind == event.KindMessage {
				summary = judge.ClaimSummary(ev.Text)
				if summary == "" {
					continue
				}
			}
			if ev.Kind == event.KindPrompt {
				summary = "user follow-up: " + judge.BoundedText(ev.Text, 512)
			}
			if ev.Kind != event.KindTool && ev.Kind != event.KindMessage && ev.Kind != event.KindPrompt {
				continue
			}
			if len(summary) > cfg.MaxJudgeInputBytes-inputBytes {
				s.judgeBudgetReason = lang.T("판정 입력 크기 상한을 넘어 호출하지 않았다")
				s.mu.Unlock()
				return
			}
			inputBytes += len(summary)
			in.Recent = append([]string{fmt.Sprintf("event:%d %s", ev.Seq, summary)}, in.Recent...)
			in.EvidenceIDs = append(in.EvidenceIDs, ev.Seq)
		}
	}
	prompt := judge.Prompt(in)
	if len(prompt) > cfg.MaxJudgeInputBytes {
		s.judgeBudgetReason = lang.T("판정 입력 크기 상한을 넘어 호출하지 않았다")
		s.mu.Unlock()
		return
	}
	// Reserve a conservative byte-based input estimate plus framing allowance.
	// Provider billing can differ; an underestimate stops subsequent calls.
	model := judge.EffectiveModel(cfg.Judge.Provider, cfg.Judge.Model)
	estimate, priced := s.prices.MicroKRW(event.Usage{In: int64(len(prompt) + 4096), Out: 256, Model: model}, time.Now())
	if !priced {
		s.judgeBudgetReason = lang.T("판정 모델 단가가 미확인이라 호출하지 않았다")
		s.mu.Unlock()
		return
	}
	var intentRevision uint64
	if s.intentRevision != nil {
		intentRevision = s.intentRevision.Number
	}
	key := fp.Hash(fmt.Sprint(intentRevision), checksHash, s.acc.FileHash, cfg.Judge.Provider, model, cfg.Judge.BaseURL, prompt)
	if err := s.judgeBudget.Reserve(key, estimate, limit, cfg.MaxJudgeCalls); err != nil {
		s.judgeBudgetReason = err.Error()
		s.mu.Unlock()
		return
	}
	if err := s.saveJudgeBudget(); err != nil {
		s.recordStorageError(err)
		s.judgeBudget.Settle(0, false)
		s.judgeBudgetReason = lang.T("판정 예산 예약 저장 실패: 호출하지 않았다")
		s.mu.Unlock()
		return
	}
	s.judgeBudgetReason = ""
	ctx, cancel := withTimeout(time.Duration(cfg.JudgeTimeoutSec) * time.Second)
	s.judgeCancel = cancel
	s.mu.Unlock()
	defer cancel()
	v, err := s.judge.Judge(ctx, in)
	v = judge.Validate(v, in)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	} // finalization already preserved a pending charge as unknown
	actual, known := s.prices.MicroKRW(v.Usage, time.Now())
	validUsage := v.Usage.In >= 0 && v.Usage.Out >= 0 && v.Usage.CacheRead >= 0 && v.Usage.CacheWrite >= 0 && v.Usage.CacheWrite1h >= 0 && v.Usage.CacheWrite1h <= v.Usage.CacheWrite && v.Usage.Total() > 0 && actual >= 0
	known = known && err == nil && validUsage
	if !validUsage {
		v.Usage = event.Usage{}
		actual = 0
	}
	s.judgeBudget.Settle(actual, known)
	s.recordStorageError(s.saveJudgeBudget())
	if !known {
		s.judgeBudgetReason = lang.T("판정 실패 또는 사용량 누락: 비용 미확인, 추가 호출 중단")
	}
	if s.judgeBudget.Overrun {
		s.judgeBudgetReason = lang.T("계측된 판정 비용이 예약액을 넘어 추가 호출을 중단했다")
	}
	ev := &event.Event{Kind: event.KindTool, Tool: "judge", RawTool: "samcheonpo.judge", TS: time.Now(), Category: event.CatWatch, Basis: "live",
		Usage: v.Usage, Summary: "drift judge: " + v.Label}
	ev.CostMicroKRW, ev.Priced = s.prices.MicroKRW(v.Usage, ev.TS)
	if !known {
		ev.Summary = "drift judge: cost_unknown"
		ev.Priced = false
	}
	s.watchCost += ev.CostMicroKRW
	s.parser.AddEvent(ev)
	s.eng.ObserveWatch(ev)
	s.eng.AddCost(ev, ev.CostMicroKRW)
	ev.Requirements = graph.Progress()
	s.persistEvent(ev)
	if v.Label == judge.Unknown {
		s.recordDecision(detect.Signal{Rule: "s3.drift", Seq: ev.Seq}, "semantic_unknown")
	}
	if !known {
		return
	}
	// Preserve incurred usage, but an old goal's verdict cannot judge a new
	// direction or restore scope enforcement while a draft awaits acceptance.
	currentGoal := s.firstPrompt
	currentAccepted := s.c != nil && s.acc.State == contract.StateAccepted
	if currentAccepted {
		currentGoal = s.c.Goal
	}
	if revision != s.contractRevision || accepted != currentAccepted || in.Goal != currentGoal {
		return
	}
	for _, issue := range v.Issues {
		rule := "s3.requirement_substitution"
		if issue.Kind == "partial_completion" {
			rule = "s5.partial_done"
		}
		if issue.Kind == "repeated_permission" {
			rule = "s3.repeated_permission"
		}
		sig := detect.Signal{Detector: strings.ToUpper(strings.Split(rule, ".")[0]), Rule: rule, Level: detect.L1, Confidence: 0.6, Estimate: true, Evidence: issue.Evidence, Facts: map[string]any{"kind": issue.Kind, "source": "semantic_judge", "requirements": issue.Requirements, "claims": issue.Claims, "results": issue.Results, "authorizations": issue.Authorizations}}
		s.deliver(s.eng.Emit(ev, []detect.Signal{sig}))
	}
	if v.Label == judge.Drift {
		s.drifts++
	} else {
		s.drifts = 0
	}
	if s.drifts == 2 {
		sig := detect.Signal{Detector: "S3", Rule: "s3.drift", Confidence: 0.7, Level: detect.L1, Estimate: true, Evidence: []int64{ev.Seq},
			Facts: map[string]any{"count": 2}}
		s.deliver(s.eng.Emit(ev, []detect.Signal{sig}))
	}
}
