package live

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/lang"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/adapter"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/config"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/contract"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/cost"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/detect"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/fp"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/hostlimit"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/intent"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/intervene"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/ledger"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/pathnorm"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/procgroup"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/receipt"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/recovery"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/sockpath"
)

// ProtocolVersion is the socket protocol version.
const ProtocolVersion = 1

// Request is one line of the socket protocol.
type Request struct {
	V       int             `json:"v"`
	Agent   string          `json:"agent"`
	Event   string          `json:"event"`
	Payload json.RawMessage `json:"payload"`
	// DeadlineUnixMs is when the hook client stops waiting (0: older client).
	DeadlineUnixMs int64 `json:"deadline_unix_ms,omitempty"`
	// peerPID is the connected client's process (0: unknown).
	peerPID int
}

// Response is the reply line. Output is printed verbatim by the hook client.
type Response struct {
	DeliveryToken string          `json:"delivery_token,omitempty"`
	V             int             `json:"v"`
	Output        json.RawMessage `json:"output,omitempty"`
	Text          string          `json:"text,omitempty"`
	Error         string          `json:"error,omitempty"`
}

// SocketPath returns the daemon socket path.
func SocketPath() string { return sockpath.Path() }

// LockPath returns the daemon lock path.
func LockPath() string { return filepath.Join(config.Home(), "run", "daemon.lock") }

// Daemon holds live sessions.
type Daemon struct {
	effectGrants effectGrants
	mu           sync.Mutex
	sessions     map[string]*Session
	versions     map[string]string // agent -> probed version
	versionProbe func(string) string
	versionReady map[string]bool
	// shapeBad holds, per agent, why one of its hook payloads stopped
	// matching what the handlers read; such an agent is observed only
	shapeBad map[string]string
	// shapeGood counts consecutive well-shaped hooks while shapeBad is
	// set; a full run ends the downgrade
	shapeGood map[string]int
	// probedAt is when an agent's version probe last finished; a probe that
	// read no version is retried after probeRetry
	probedAt  map[string]time.Time
	db        *ledger.DB
	prices    *cost.Table
	resources resourceRegistry
	heavy     heavyRegistry // heavy test runs per workspace, across sessions
	host      hostRegistry  // build output per workspace, across sessions
	last      time.Time
	Idle      time.Duration
	ln        net.Listener
	ended     map[string]bool
	serving   sync.WaitGroup
	ending    sync.WaitGroup
	done      chan struct{}
	swarm     swarmRegistry
	agent     *AgentChannel
	approvals approvalStore
}

// Run starts the daemon (blocking). It exits after Idle without requests.
func Run(dbPath string, idle time.Duration) error {
	return RunWithAgentChannel(dbPath, idle, AgentChannel{})
}

func RunWithAgentChannel(dbPath string, idle time.Duration, agent AgentChannel) error {
	if err := agent.validate(); err != nil {
		return err
	}
	if err := procgroup.MkdirAllPrivate(filepath.Join(config.Home(), "run")); err != nil {
		return err
	}
	lf, err := os.OpenFile(LockPath(), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lf.Close()
	if err := procgroup.LockExclusive(lf); err != nil {
		return errors.New(lang.T("데몬이 이미 실행 중이다"))
	}
	// the lock file names the holder so tools can stop this daemon
	_ = lf.Truncate(0)
	_, _ = lf.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	sock := SocketPath()
	_ = os.Remove(sock)
	var agentListener net.Listener
	if agent.Socket != "" {
		agentListener, err = agent.listen()
		if err != nil {
			return err
		}
		defer agentListener.Close()
	}
	// The hook starts its response deadline as soon as it connects.
	// Prepare the ledger and price table within the startup budget.
	db, err := ledger.Open(dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	prices, err := cost.Load(filepath.Join(config.Home(), "prices.yml"))
	if err != nil {
		return err
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	defer ln.Close()
	_ = os.Chmod(sock, 0o600)
	// A daemon that died leaves its sessions open. Only one daemon runs at a
	// time, so an observation that is still open here belongs to a daemon
	// that is gone. Closing it makes the stored analysis reachable again
	// instead of leaving the session out of reach forever.
	if n, err := db.CloseLostObservations(ledger.ObservationDaemonLost, time.Now()); err != nil {
		fmt.Fprintf(os.Stderr, lang.T("samcheonpo: 잃어버린 관측 종료 실패: %v\n"), err)
	} else if n > 0 {
		fmt.Fprintf(os.Stderr, lang.T("samcheonpo: 이전 데몬이 남긴 관측 %d건을 종료했다\n"), n)
	}
	ingestHookMisses(db)
	d := &Daemon{sessions: map[string]*Session{}, versions: map[string]string{}, db: db, prices: prices, last: time.Now(), Idle: idle, ln: ln, done: make(chan struct{})}
	var agentAccept sync.WaitGroup
	if agentListener != nil {
		d.agent = &agent
		agentAccept.Go(func() { d.acceptConnections(agentListener, true) })
	}
	go d.idleWatch()
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigs)
	go func() {
		select {
		case <-sigs:
			d.ln.Close()
		case <-d.done:
		}
	}()
	d.acceptConnections(ln, false)
	if agentListener != nil {
		_ = agentListener.Close()
		agentAccept.Wait()
	}
	// streams such as the HUD hold a connection open until this closes; waiting
	// for them first would block shutdown for as long as the reader stays idle
	close(d.done)
	d.serving.Wait()
	// a receipt waiting for a comparison is written with the comparison cut
	// short rather than holding shutdown for minutes
	d.heavy.stopAllBaselines()
	d.ending.Wait()
	d.mu.Lock()
	var sessions []*Session
	for _, s := range d.sessions {
		sessions = append(sessions, s)
	}
	d.mu.Unlock()
	var finalErr error
	for _, s := range sessions {
		if _, err := s.CloseObservation(); err != nil {
			finalErr = errors.Join(finalErr, fmt.Errorf(lang.T("세션 %s: %w"), s.ID, err))
		}
	}
	_ = os.Remove(sock)
	return finalErr
}

func (d *Daemon) acceptConnections(ln net.Listener, agent bool) {
	for {
		c, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		allowed := false
		if agent {
			uid, _, ok := linuxPeer(c)
			allowed = ok && uid == d.agent.UID
		} else {
			allowed = samePeerUser(c)
		}
		if !allowed {
			_ = c.Close()
			continue
		}
		d.serving.Go(func() {
			defer func() {
				if r := recover(); r != nil {
					fmt.Fprintf(os.Stderr, lang.T("samcheonpo: 요청 처리 중 오류: %v\n"), r)
					_ = c.Close()
				}
			}()
			d.serveChannel(c, agent)
		})
	}
}

// maxQuietWithSessions bounds how long open sessions keep an idle daemon.
const maxQuietWithSessions = 6 * time.Hour

// watchBudget is how many file watchers the daemon may hold at once.
//
// Each live session holds one watch instance, and on Linux that is one
// inotify instance charged to the user's budget. The kernel limits how many
// one user may hold, and a daemon that outgrows the limit cannot open a
// watcher for a new session: the monitor then observes nothing while it
// still reports itself available, and it takes the user's other tools down
// with it. The daemon therefore keeps well under the host limit and reclaims
// the least recently used watchers when it reaches its own.
// watchBudget is a variable so a test can supply a budget without touching
// the host.
var watchBudget = hostWatchBudget

func hostWatchBudget() int {
	// Only the limit is read here. Counting the instances in use walks
	// every process descriptor, and this runs on the session-creation path,
	// where a hook is waiting.
	limit, ok := hostlimit.InotifyLimit()
	if !ok {
		return defaultWatchBudget
	}
	budget := limit / 4
	if budget < 4 {
		budget = 4
	}
	if budget > defaultWatchBudget {
		budget = defaultWatchBudget
	}
	return budget
}

// defaultWatchBudget bounds the watchers when the host exposes no limit.
const defaultWatchBudget = 32

// reclaimWatchers gives watch instances back to the host when the daemon
// holds more than its budget. It releases the least recently used watchers
// first and never ends a session: an agent that is still running must not
// lose its session because the host ran out of watch instances.
//
// The caller must hold d.mu. The daemon takes d.mu before s.mu everywhere
// else, and this follows the same order.
// stopping reports a daemon that has begun to shut down.
func (d *Daemon) stopping() bool {
	select {
	case <-d.done:
		return true
	default:
		return false
	}
}

func (d *Daemon) reclaimWatchers() {
	budget := watchBudget()
	type candidate struct {
		ws     *Workspace
		active time.Time
	}
	var live []candidate
	for _, s := range d.sessions {
		if s == nil {
			continue
		}
		s.mu.Lock()
		ws := s.ws
		s.mu.Unlock()
		if ws == nil || !ws.Watching() {
			continue
		}
		live = append(live, candidate{ws: ws, active: s.activeAt()})
	}
	if len(live) <= budget {
		return
	}
	sort.Slice(live, func(i, j int) bool { return live[i].active.Before(live[j].active) })
	for i := 0; i < len(live)-budget; i++ {
		live[i].ws.StopWatching()
	}
}

func (d *Daemon) idleWatch() {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	lastSweep := time.Now()
	for {
		select {
		case <-d.done:
			return
		case <-t.C:
		}
		if time.Since(lastSweep) >= sweepInterval {
			lastSweep = time.Now()
			d.reapIdleSessions()
		}
		d.mu.Lock()
		quiet := time.Since(d.last)
		open := 0
		for _, s := range d.sessions {
			s.mu.Lock()
			if !s.closed {
				open++
			}
			s.mu.Unlock()
		}
		d.mu.Unlock()
		// a live session keeps its state (rollback points, advice) until it
		// ends; a session that never sent SessionEnd is released after 6 hours
		idle := quiet > d.Idle && (open == 0 || quiet > maxQuietWithSessions)
		if idle {
			d.ln.Close()
			return
		}
	}
}

// sessionIdleLimit is how long a session may stay silent before the daemon
// releases it.
//
// An agent that never reports the end of its session would otherwise hold
// its watcher and its place in the ledger for as long as the daemon runs.
// The limit is long enough that a session paused by a person is not cut
// off, and the release says only that the observation stopped. It never
// says the agent ended.
const sessionIdleLimit = 6 * time.Hour

// sweepInterval is how often the daemon looks for sessions that went silent
// or whose agent process ended.
const sweepInterval = time.Minute

// hostExitGrace is how long a session whose agent process ended stays
// open, so the hook that was already on its way is still recorded.
const hostExitGrace = 30 * time.Second

// reapIdleSessions releases the sessions that went silent, and closes those
// whose agent process ended without a SessionEnd.
//
// A headless run (an agent started with a prompt that exits when it is
// done) and a closed terminal end the agent without the SessionEnd hook.
// Waiting for the idle limit would keep the file watcher of each such
// session for hours, and several runs in one project hold several
// watchers on the same folder. The process is named by its ID and start
// time, so a reused ID is not mistaken for the agent.
//
// A session that never reports the end of its session keeps everything it
// holds: the file watcher, the workspace fingerprint and its place in the
// ledger. A gateway-style agent that opens many sessions and closes none
// fills the host that way. Releasing the session gives the watcher back and
// records what was observed, so the evidence stays and the host recovers.
//
// The session is not marked ended. An agent that comes back later starts a
// new observation under the same session ID, the same way a session that
// was closed and resumed does.
func (d *Daemon) reapIdleSessions() {
	d.mu.Lock()
	var idle, exited []*Session
	for _, s := range d.sessions {
		if s == nil {
			continue
		}
		s.mu.Lock()
		closed := s.closed
		last := s.lastActive
		gone := s.hostGone()
		s.mu.Unlock()
		if closed || last.IsZero() {
			continue
		}
		switch {
		case gone && time.Since(last) >= hostExitGrace:
			exited = append(exited, s)
		case time.Since(last) >= sessionIdleLimit:
			idle = append(idle, s)
		}
	}
	d.mu.Unlock()
	for _, s := range exited {
		if _, err := s.CloseExited(); err != nil {
			fmt.Fprintf(os.Stderr, lang.T("samcheonpo: 종료된 에이전트의 세션 %s 정리 실패: %v\n"), s.ID, err)
			continue
		}
		d.mu.Lock()
		if d.sessions[s.ID] == s {
			delete(d.sessions, s.ID)
		}
		d.mu.Unlock()
	}
	for _, s := range idle {
		if _, err := s.ReapObservation(); err != nil {
			fmt.Fprintf(os.Stderr, lang.T("samcheonpo: 무활동 세션 %s 정리 실패: %v\n"), s.ID, err)
			continue
		}
		d.mu.Lock()
		if d.sessions[s.ID] == s {
			delete(d.sessions, s.ID)
		}
		d.mu.Unlock()
	}
}

func (d *Daemon) serve(c net.Conn) {
	d.serveChannel(c, false)
}

// Reuse the request buffer across connections. Each connection owns its
// reader until the delivery acknowledgement has also been consumed.
var socketReaders = sync.Pool{New: func() any { return bufio.NewReaderSize(nil, 1<<20) }}

func (d *Daemon) serveChannel(c net.Conn, agent bool) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Minute))
	rd := socketReaders.Get().(*bufio.Reader)
	rd.Reset(c)
	defer func() {
		rd.Reset(nil)
		socketReaders.Put(rd)
	}()
	line, err := readSocketLine(rd, 34<<20)
	if err != nil && len(line) == 0 {
		return
	}
	d.mu.Lock()
	d.last = time.Now()
	d.mu.Unlock()
	var req Request
	var slot *ackSlot
	resp := Response{V: ProtocolVersion}
	if err := json.Unmarshal(line, &req); err != nil {
		resp.Error = lang.T("잘못된 요청: ") + err.Error()
	} else if req.V != ProtocolVersion {
		resp.Error = fmt.Sprintf(lang.T("지원하지 않는 프로토콜 버전 %d"), req.V)
	} else if agent && !d.agent.sanitize(&req) {
		resp.Error = "request is unavailable on the agent socket"
	} else if d.agent != nil && !agent && !controlEvent(req.Event) {
		resp.Error = "hook events require the isolated agent socket"
	} else if req.Event == "HUDStream" {
		d.streamHUD(c, req)
		return
	} else {
		var err error
		req.peerPID = hookPeerPID(c)
		resp.Output, resp.Text, slot, err = d.handleAck(req)
		if err != nil {
			resp.Error = err.Error()
		}
	}
	s := d.recoverySession(req, resp.Output)
	if s != nil || (slot.pending() && len(resp.Output) > 0) {
		var token [16]byte
		if _, err := rand.Read(token[:]); err == nil {
			resp.DeliveryToken = hex.EncodeToString(token[:])
		}
	}
	b, _ := json.Marshal(resp)
	wire := append(b, '\n')
	if n, err := c.Write(wire); err != nil || n != len(wire) {
		return
	}
	if resp.DeliveryToken == "" {
		return
	}
	slot.emitted()
	if s != nil {
		s.markRecoveryOutput(resp.Output, recovery.Emitted)
	}
	// Responses that carry advice, a block or a recovery request a one-way
	// receipt. The client sends it after printing; a client that never got
	// the response (deadline passed, output failed) sends none, and a missing
	// receipt never becomes delivery proof. This wait runs after the reply
	// and does not delay the hook.
	_ = c.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	ackLine, err := readSocketLine(rd, 1024)
	if err != nil {
		return
	}
	var ack struct {
		DeliveryToken string `json:"delivery_token"`
		Printed       bool   `json:"printed"`
	}
	if json.Unmarshal(ackLine, &ack) == nil && ack.Printed && ack.DeliveryToken == resp.DeliveryToken {
		if s != nil {
			s.markRecoveryOutput(resp.Output, recovery.Delivered)
		}
		slot.confirm()
	}
}

func (d *Daemon) handle(req Request) (json.RawMessage, string, error) {
	out, text, _, err := d.handleAck(req)
	return out, text, err
}

// handleAck is handle with the delivery slot of a hook response.
func (d *Daemon) handleAck(req Request) (json.RawMessage, string, *ackSlot, error) {
	slot := &ackSlot{}
	out, text, err := d.handleWith(req, slot)
	return out, text, slot, err
}

func (d *Daemon) handleWith(req Request, slot *ackSlot) (json.RawMessage, string, error) {
	switch req.Event {
	case "Ping":
		return nil, "pong", nil
	case "ControlStatus":
		if d.agent != nil {
			return nil, "separate_linux_uid", nil
		}
		return nil, "local_user", nil
	case "ObservationStatus":
		var in struct {
			Session string `json:"session_id"`
		}
		if err := json.Unmarshal(req.Payload, &in); err != nil {
			return nil, "", err
		}
		d.mu.Lock()
		s := d.sessions[in.Session]
		d.mu.Unlock()
		if s == nil {
			return nil, "", errors.New(lang.T("세션을 찾을 수 없다"))
		}
		s.mu.Lock()
		var generation uint64
		if s.ws != nil {
			generation = s.ws.Generation()
		}
		b, err := json.Marshal(map[string]any{"prompts": s.prompts, "tool_calls": len(s.byTool), "observed_events": len(s.eng.St.Events), "queue_rejected": s.queueRejected.Load(), "workspace_generation": generation})
		s.mu.Unlock()
		return nil, string(b), err
	case "AgentStatus":
		var in struct {
			Agent string `json:"agent"`
		}
		if err := json.Unmarshal(req.Payload, &in); err != nil {
			return nil, "", err
		}
		if _, ok := adapter.Profiles[in.Agent]; !ok {
			return nil, "", errors.New(lang.T("알 수 없는 에이전트"))
		}
		d.mu.Lock()
		d.ensureProbe(in.Agent)
		version := d.versions[in.Agent]
		_, tested := adapter.Resolve(in.Agent, version)
		caps := d.capsFor(in.Agent)
		ready, tracked := d.versionReady[in.Agent]
		if !tracked && version != "" {
			ready = true
		}
		exitPath, advicePath := adapter.EvidencePaths(in.Agent, caps)
		b, _ := json.Marshal(map[string]any{"version": version, "ready": ready, "tested": tested, "caps": caps,
			"shape_mismatch": d.shapeBad[in.Agent], "result_source": exitPath, "advice_path": advicePath})
		d.mu.Unlock()
		return nil, string(b), nil
	case "Shutdown":
		go d.ln.Close()
		return nil, "bye", nil
	case "Statusline":
		var in struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(req.Payload, &in)
		d.mu.Lock()
		s := d.sessions[in.SessionID]
		d.mu.Unlock()
		if s == nil {
			return nil, "", nil
		}
		return nil, s.Statusline(), nil
	case "HUD":
		var in struct {
			SessionID string `json:"session_id"`
			Root      string `json:"root"`
		}
		_ = json.Unmarshal(req.Payload, &in)
		s := d.latest(in.Root, in.SessionID)
		if s == nil {
			return nil, "", nil
		}
		b, err := json.Marshal(s.hudPayload())
		return b, "", err
	case "Command":
		var in CommandInput
		if err := json.Unmarshal(req.Payload, &in); err != nil {
			return nil, "", err
		}
		if d.agent != nil && approvalRequired(in) {
			return nil, "", errors.New("approval required on the control socket")
		}
		text, err := d.command(in)
		return nil, text, err
	case "PrepareApproval", "ApplyApproval":
		if d.agent == nil {
			return nil, "", errors.New("the separate control channel is disabled")
		}
		var in approvalRequest
		if err := json.Unmarshal(req.Payload, &in); err != nil {
			return nil, "", err
		}
		text, err := d.approve(req.Event == "ApplyApproval", in)
		return nil, text, err
	}
	agent := req.Agent
	if agent == "" {
		agent = "claude"
	}
	events, inputs, err := translateIn(agent, req.Event, req.Payload)
	if err != nil {
		if agent == "cursor" {
			d.markShapeBad(agent, lang.T("Cursor: 훅 JSON 형식 오류"))
			return nil, "", errors.New(lang.T("Cursor 훅 JSON 형식 오류"))
		}
		return nil, "", err
	}
	var out json.RawMessage
	claudeEvent := ""
	var deadline time.Time
	if req.DeadlineUnixMs > 0 {
		deadline = time.UnixMilli(req.DeadlineUnixMs)
	}
	for i, ev := range events {
		if inputs[i].Cursor != nil && inputs[i].Cursor.Shape != "" {
			d.markShapeBad(agent, inputs[i].Cursor.Shape)
			continue
		}
		if inputs[i].Copilot != nil && inputs[i].Copilot.Shape != "" {
			d.markShapeBad(agent, inputs[i].Copilot.Shape)
			continue
		}
		inputs[i].Deadline = deadline
		inputs[i].Ack = slot
		inputs[i].PeerPID = req.peerPID
		if d.agent != nil {
			inputs[i].Cwd = d.agent.Root
			inputs[i].TranscriptPath, inputs[i].AgentTranscriptPath = "", ""
		}
		out, err = d.handleHook(agent, ev, inputs[i])
		if err != nil {
			return nil, "", err
		}
		claudeEvent = ev
	}
	return translateOut(agent, req.Event, claudeEvent, out, adapter.Profiles[agent].Caps.FailClosed), "", nil
}

func (d *Daemon) session(id, agent, root, transcript string) (*Session, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ended[id] {
		return nil, errors.New(lang.T("이미 종료된 세션이다"))
	}
	if s := d.sessions[id]; s != nil {
		if s.Agent != agent {
			return nil, errors.New(lang.T("다른 에이전트와 세션 ID가 충돌한다; 새 세션 ID가 필요하다"))
		}
		abs, err := pathnorm.Absolute(root)
		known, knownErr := pathnorm.Absolute(s.Root)
		if err != nil || knownErr != nil || filepath.Clean(abs) != filepath.Clean(known) {
			return nil, errors.New(lang.T("세션 ID가 다른 프로젝트 경로에 재사용되었습니다"))
		}
		s.mu.Lock()
		s.attachChildTranscript(transcript)
		s.mu.Unlock()
		return s, nil
	}
	if _, ok := d.versions[agent]; !ok {
		d.ensureProbe(agent)
	}
	// until the probe has finished the agent is observed; after it, the
	// profile applies whatever the version, as long as payloads match
	caps := adapter.Observe(agent)
	ready, tracked := d.versionReady[agent]
	cause := observeCauseFor(caps, agent, ready, tracked)
	if ready || (!tracked && d.versions[agent] != "") {
		caps = d.capsFor(agent)
		cause = observeCauseFor(caps, agent, ready, tracked)
	}
	ingestHookMisses(d.db)
	// Give the host its watch budget back before taking another one.
	d.reclaimWatchers()
	s, err := openSession(id, agent, root, transcript, d.db, d.prices, caps, d.agent != nil)
	if err != nil {
		return nil, err
	}
	if reason := d.shapeBad[agent]; reason != "" {
		s.shapeNote = reason
	}
	s.hostVersion = d.versions[agent]
	s.daemon = d
	s.publishBoundary()
	go s.recordSessionStart()
	s.observeCause = cause
	d.sessions[id] = s
	if parent, err := s.db.SessionParent(agent, id, intent.ProjectID(s.Root)); err == nil {
		s.nativeParent = parent
		d.swarm.register(id, parent, false, d.treeLimitLocked(s, parent))
	}
	if l := s.taskLink; l != nil && l.ParentSessionID != "" {
		// an explicit handoff link is lineage evidence
		d.swarm.register(id, l.ParentSessionID, l.IncludesChildren, d.treeLimitLocked(s, l.ParentSessionID))
	}
	if err := d.restoreNativeTreeLocked(s); err != nil {
		s.mu.Lock()
		s.recordStorageError(err)
		s.mu.Unlock()
	}
	return s, nil
}

// ensureProbe requires d.mu. Unknown versions stay observation-only.
func (d *Daemon) ensureProbe(agent string) {
	if v, ok := d.versions[agent]; ok {
		// A probe that read no version (a slow start under load, a busy
		// host) would leave every session of the agent observation-only
		// until the daemon restarts; try again once probeRetry has passed.
		if v != "" || !d.versionReady[agent] || time.Since(d.probedAt[agent]) < probeRetry {
			return
		}
	}
	if d.versions == nil {
		d.versions = map[string]string{}
	}
	d.versions[agent] = ""
	if d.versionReady == nil {
		d.versionReady = map[string]bool{}
	}
	d.versionReady[agent] = false
	go d.probeAgent(agent)
}

func (d *Daemon) probeAgent(agent string) {
	probe := d.versionProbe
	if probe == nil {
		probe = adapter.ProbeVersion
	}
	version := probe(agent)
	d.mu.Lock()
	d.versions[agent] = version
	caps := d.capsFor(agent)
	cause := observeCauseFor(caps, agent, true, true)
	var sessions []*Session
	for _, s := range d.sessions {
		if s.Agent == agent {
			sessions = append(sessions, s)
		}
	}
	d.mu.Unlock()
	for _, s := range sessions {
		s.mu.Lock()
		if !s.closed {
			s.caps = caps
			s.hostVersion = version
		}
		s.observeCause = cause
		s.mu.Unlock()
	}
	d.mu.Lock()
	d.versionReady[agent] = true
	if d.probedAt == nil {
		d.probedAt = map[string]time.Time{}
	}
	d.probedAt[agent] = time.Now()
	d.mu.Unlock()
}

// probeRetry is how long a failed version probe stands before the next
// hook of that agent probes again.
var probeRetry = 30 * time.Second

func (d *Daemon) drop(id string) {
	d.mu.Lock()
	if d.ended == nil {
		d.ended = map[string]bool{}
	}
	d.ended[id] = true
	delete(d.sessions, id)
	d.mu.Unlock()
}

// CommandInput is a slash command request.
type CommandInput struct {
	Name    string `json:"name"`
	Root    string `json:"root"`
	Session string `json:"session"`
	Arg     string `json:"arg"`
}

// latest picks the most recently active session for a project root.
func (d *Daemon) latest(root, id string) *Session {
	d.mu.Lock()
	defer d.mu.Unlock()
	if id != "" {
		if s := d.sessions[id]; s != nil {
			return s
		}
		return nil
	}
	var cands []*Session
	for _, s := range d.sessions {
		if root == "" || sameDir(s.Root, root) {
			cands = append(cands, s)
		}
	}
	if len(cands) == 0 {
		return nil
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].activeAt().After(cands[j].activeAt()) })
	return cands[0]
}

func sameDir(a, b string) bool {
	ca, _ := pathnorm.Absolute(a)
	cb, _ := pathnorm.Absolute(b)
	return ca == cb || strings.HasPrefix(cb, ca+string(filepath.Separator))
}

// command implements the plugin slash commands.
func (d *Daemon) command(in CommandInput) (string, error) {
	s := d.latest(in.Root, in.Session)
	if s == nil {
		return "", errors.New(lang.T("이 프로젝트에서 삼천포가 보고 있는 세션이 없다"))
	}
	s.opMu.RLock()
	defer s.opMu.RUnlock()
	return d.commandSession(s, in, nil)
}

func (d *Daemon) commandSession(s *Session, in CommandInput, authority *string) (string, error) {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed && in.Name != "status" && in.Name != "summary" && in.Name != "card" {
		return "", errors.New(lang.T("이미 종료된 세션이다"))
	}
	switch in.Name {
	case "effects", "approve-effect", "reject-effect", "settle-effect", "reconsider-effect":
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.effectCommand(in.Name, strings.TrimSpace(in.Arg))
	case "agent":
		return s.Agent, nil
	case "request":
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.eng.RequestText(), nil
	case "card":
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.goalCard("").Text(), nil
	case "accept":
		c, raw, err := contract.Load(s.Root)
		if err != nil {
			return "", fmt.Errorf(lang.T("계약 파일 오류: %w"), err)
		}
		if c == nil {
			return "", errors.New(lang.T(".samcheonpo/contract.yml이 없다"))
		}
		if s.isolated && (c.PinTests == nil || !c.PinTests.None) {
			return "", errors.New("isolated contracts require pin_tests: none")
		}
		if authority != nil && fp.Hash(string(raw)) != *authority {
			return "", errors.New("the approved contract contents changed")
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		acc, err := contract.Accept(s.Root, c, raw, time.Now())
		if err != nil {
			return "", err
		}
		s.setContract(c, acc)
		// a contract accepted during the session starts the comparisons from
		// the state it was accepted in
		go s.recordSessionStart()
		s.recordStorageError(s.recordIntentCommand(intent.Change{Kind: intent.Confirmed, Goal: c.Goal}))
		if d.db != nil {
			s.recordStorageError(d.db.RecordContract(s.ID, c.ChecksHash(), "accepted"))
		}
		if s.storageErr != nil {
			return "", s.storageErr
		}
		return s.pick("계약을 수락했다. 이제 진척은 이 계약의 완료 조건으로 잰다.\n", "Contract accepted. Progress is now measured by this contract's completion criteria.\n") + contract.PinSummary(acc) + strings.TrimSuffix(contract.PlainSummary(c), lang.T("\n[/samcheonpo:accept 맞아요]  [/samcheonpo:edit 고칠래요]  [/samcheonpo:skip 계약 없이 진행]")), nil
	case "edit":
		s.mu.Lock()
		defer s.mu.Unlock()
		acc, err := contract.RequestChange(s.Root, in.Arg)
		if err != nil {
			s.recordStorageError(err)
			s.setContract(s.c, contract.Acceptance{State: contract.StateDraft, RequestedGoal: lang.T("계약 수정 요청 저장 실패; 재수락 필요")})
			return "", err
		}
		s.setContract(s.c, acc)
		s.recordStorageError(s.recordIntentCommand(intent.Change{Kind: intent.Redirect, Goal: acc.RequestedGoal}))
		if s.storageErr != nil {
			return "", s.storageErr
		}
		return s.pick("이전 계약의 검사·범위 승인을 보류했다. 계약 파일은 ", "The earlier contract's check and scope approvals are on hold. The contract file is at ") + contract.Path(s.Root) + s.pick("에 있다. 요청을 반영한 뒤 /samcheonpo:accept로 새 초안을 수락하면 된다. 새 권한·검사 실행은 승인되지 않았다.\n", ". After reflecting the request, accept the new draft with /samcheonpo:accept. No new permissions or check runs have been approved.\n") + s.goalCard("").Text(), nil
	case "skip":
		s.mu.Lock()
		defer s.mu.Unlock()
		acc := contract.Acceptance{State: contract.StateSkipped}
		if err := contract.SaveAcceptance(s.Root, acc); err != nil {
			return "", err
		}
		s.setContract(s.c, acc)
		if d.db != nil {
			s.recordStorageError(d.db.RecordContract(s.ID, "", "skipped"))
		}
		if s.storageErr != nil {
			return "", s.storageErr
		}
		return s.pick("계약 없이 진행한다. 진척은 오류 감소와 산출물 증가로만 추정한다.", "Continuing without a contract. Progress is only estimated from fewer errors and more output."), nil
	case "keep":
		s.mu.Lock()
		v := s.lastPrimary
		if v != nil {
			s.acknowledgeRecovery(v.ID)
		}
		s.unresolved = nil
		s.mu.Unlock()
		if v == nil {
			return s.pick("되돌릴 판정이 없다.", "There is no verdict to release."), nil
		}
		label, reason := "ignore_once", in.Arg
		switch in.Arg {
		case "", "normal", "정상":
			label, reason = "false_positive", "normal"
		case "wrong", "근거":
			label, reason = "false_positive", "wrong_evidence"
		case "now", "지금만":
			label, reason = "ignore_once", "now"
		}
		if err := d.db.AddFeedback(v.ID, s.ID, v.Rule, label, reason, "", s.Root); err != nil {
			return "", err
		}
		s.mu.Lock()
		s.applyOverrides()
		s.eng.Cfg = s.Cfg
		if label == "false_positive" {
			// Released for this goal revision, rule and target only; another
			// target or a new goal is judged afresh.
			s.released[s.adviceKey(*v)] = true
			if frozen, _ := v.Facts["frozen"].(bool); frozen {
				s.eng.ReleaseFreeze()
			}
		} else {
			delete(s.advised, s.adviceKey(*v)) // "just this once": advise again before blocking
		}
		gate := label != "false_positive" && stopGateRule(v.Rule)
		if gate {
			// a held turn end is not advice: "just this once" lets the next
			// held end through, and the gate judges the one after afresh
			s.stopPassOnce = true
		}
		s.mu.Unlock()
		target, _ := v.Facts["path"].(string)
		if target == "" {
			target, _ = v.Facts["cmd"].(string)
		}
		scope := s.pick("지금 작업 목표 안에서", "within the current goal")
		if target != "" {
			scope += s.pick(" `"+target+"`에 대한", " for `"+target+"`")
		}
		if label == "false_positive" {
			return fmt.Sprintf(s.pick("'%s' 판정을 오탐으로 기록했다. %s 같은 판정은 다시 막지 않는다. 다른 대상이나 새 목표에는 적용되지 않고, 보호 경로와 예산 제한은 그대로다. 같은 판정이 이 프로젝트에서 3번 오탐으로 기록되면 기준을 한 단계 올린다.", "Recorded verdict '%s' as a false positive. The same verdict %s will not block again. This does not apply to other targets or new goals, and protected paths and budget limits stay in place. Three false positives for the same verdict in this project raise its threshold one step."), receipt.Describe(*v), scope), nil
		}
		if gate {
			return s.pick("다음 종료 한 번은 보류하지 않는다. 그 뒤의 종료는 다시 판정한다.", "The next stop will not be held. Stops after that are judged again."), nil
		}
		return s.pick("이번 한 번만 넘어간다. 같은 일이 다시 생기면 막기 전에 먼저 안내한다.", "Letting this one through. If the same thing happens again you will get advice before any block."), nil
	case "steer":
		s.mu.Lock()
		v := s.lastPrimary
		if v != nil {
			s.acknowledgeRecovery(v.ID)
		}
		ctx := s.msgContext()
		s.mu.Unlock()
		if v == nil {
			return s.pick("지금 바꿀 방향이 없다.", "There is no direction to change right now."), nil
		}
		return s.pick("아래 내용을 에이전트에게 전달한다.\n\n", "Passing this to the agent.\n\n") + intervene.Agent(*v, ctx, "prescription"), nil
	case "summary":
		return s.plainSummary(), nil
	case "extend":
		return d.extend(s, in.Arg)
	case "rollback":
		if s.isolated {
			return "", errors.New("workspace rollback is unavailable on the isolated hook channel")
		}
		return s.rollback(in.Arg)
	case "check":
		res := s.checkpoint(false)
		s.mu.Lock()
		manual := s.verificationCandidates().ManualPending
		s.mu.Unlock()
		if res == nil {
			if manual > 0 {
				return fmt.Sprintf(s.pick("자동 실행할 검사는 없다. 수동 완료 조건 %d개는 별도 확인이 필요하다.\n", "No checks to run automatically. %d manual completion criteria need separate confirmation.\n"), manual), nil
			}
			return s.pick("수락된 계약이 없어 실행할 검사가 없다.", "No accepted contract, so there are no checks to run."), nil
		}
		var b strings.Builder
		for _, r := range res {
			st := s.pick("통과", "passed")
			switch {
			case r.Skipped != "":
				st = s.pick("건너뜀: ", "skipped: ") + r.Skipped
			case r.Reused:
				st = s.pick("기존 통과 근거 재사용: ", "reused passing evidence: ") + r.ReuseReason
			case r.Truncated:
				st = s.pick("미확인: 출력 한도를 넘어 완전한 결과를 확보하지 못했다", "unconfirmed: output limit exceeded, so the full result was not captured")
			case r.TimedOut:
				st = s.pick("시간 초과", "timed out")
			case !r.Pass:
				st = fmt.Sprintf(s.pick("실패 (종료 코드 %d)", "failed (exit code %d)"), r.ExitCode)
			}
			if r.SideEffect {
				st += s.pick(", 작업 폴더를 바꿔 자동 실행에서 뺐다", ", changed the working folder and was removed from automatic runs")
			}
			if !r.Reused && r.ReuseReason != "" {
				st += ", " + r.ReuseReason
			}
			fmt.Fprintf(&b, "%s: %s\n", r.Command, st)
			if r.StopReason != "" && r.Pass && r.Skipped == "" && r.Evidence != nil {
				fmt.Fprintf(&b, s.pick("이 검사의 종료 이유: %s (근거 %s)\n", "Why this check ended: %s (evidence %s)\n"), r.StopReason, r.Evidence.ID)
			}
		}
		if manual > 0 {
			fmt.Fprintf(&b, s.pick("수동 완료 조건 %d개는 별도 확인이 필요하다. 자동 검사 통과는 전체 목표 완료를 뜻하지 않는다.\n", "%d manual completion criteria need separate confirmation. Automatic checks passing does not mean the whole goal is done.\n"), manual)
		}
		return b.String(), nil
	case "status":
		return s.Statusline(), nil
	}
	return "", fmt.Errorf(lang.T("알 수 없는 명령 %s"), in.Name)
}

func (s *Session) plainSummary() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.eng.St
	var b strings.Builder
	if n := s.queueRejected.Load(); n > 0 {
		fmt.Fprintf(&b, s.pick("관측 큐 포화로 %d건을 처리하지 못했습니다. 개입과 완료 판정을 중단했으며 이 요약은 불완전합니다.\n", "The observation queue was full and %d items were not processed. Interventions and completion judgment stopped, and this summary is incomplete.\n"), n)
	}
	if s.storageErr != nil {
		b.WriteString(s.pick("기록 저장에 실패해 이 요약은 불완전할 수 있습니다.\n", "Saving records failed, so this summary may be incomplete.\n"))
	}
	if s.judgeBudgetReason != "" {
		fmt.Fprintf(&b, s.pick("감시 판정: %s\n", "Monitor verdict: %s\n"), s.judgeBudgetReason)
	}
	b.WriteString(s.pick("시험 변경:\n", "Test changes:\n"))
	for _, l := range s.testSection() {
		b.WriteString("- " + l + "\n")
	}
	b.WriteString(s.requestVsNow())
	met, total := s.criteria()
	if total > 0 {
		fmt.Fprintf(&b, s.pick("끝난 것: 완료 조건 %d개 중 %d개 충족.\n", "Done: %[2]d of %[1]d completion criteria met.\n"), total, met)
	} else if len(st.ProgressSeqs) > 0 {
		b.WriteString(s.pick("끝난 것: 계약이 없어 정확히 잴 수 없지만 파일이 늘고 오류가 줄어든 구간이 있었다.\n", "Done: there is no contract to measure exactly, but files grew and errors fell during part of this session.\n"))
	} else {
		b.WriteString(s.pick("끝난 것: 아직 확인된 진척이 없다.\n", "Done: no confirmed progress yet.\n"))
	}
	var blocked []string
	for _, v := range s.eng.Verdicts {
		if v.Primary && v.Level >= detect.L1 {
			blocked = append(blocked, receipt.Describe(v))
		}
	}
	if len(blocked) > 0 {
		if len(blocked) > 3 {
			blocked = blocked[len(blocked)-3:]
		}
		b.WriteString(s.pick("막힌 것: ", "Blocked: ") + strings.Join(blocked, "; ") + ".\n")
	}
	observedTokens, unpriced, _, _ := s.measuredUsage()
	if observedTokens == 0 {
		b.WriteString(s.pick("비용·사용량: 미확인(계측 부재는 무료라는 뜻이 아닙니다).\n", "Cost and usage: unknown (no measurement does not mean free).\n"))
	} else if unpriced > 0 {
		fmt.Fprintf(&b, s.pick("계측된 사용량: %d토큰. 단가 누락으로 전체 환산액은 미확인입니다.\n", "Measured usage: %d tokens. The total amount is unknown because a price is missing.\n"), observedTokens)
	} else {
		fmt.Fprintf(&b, s.pick("API 환산액(계측분): %s, 마지막 진척 이후 %s. 실제 청구액·절감액은 미확인입니다.\n", "API-equivalent amount (measured): %s, %s since the last progress. The actual charge and any saving are unknown.\n"), s.amountContext().Amount(cost.Won(st.TotalMicro)), s.amountContext().Amount(cost.Won(st.TotalMicro-st.ProgressMark)))
	}
	next := s.pick("남은 일을 한 가지만 골라 그것부터 끝내 달라고 하면 됩니다.", "You can ask it to pick one remaining task and finish that first.")
	if s.c != nil && total > met {
		for _, c := range s.c.MachineChecks() {
			if r, ok := s.checks[c.ID]; !ok || !r.Pass {
				next = fmt.Sprintf(s.pick("다음 지시 추천: \"`%s`가 통과하도록 고쳐 줘. 다른 파일은 건드리지 마.\"", "Suggested next instruction: \"Make `%s` pass, and leave other files alone.\""), c.Check)
				break
			}
		}
	}
	for i := len(s.recoveries) - 1; i >= 0 && !(total > 0 && met == total); i-- {
		a := s.recoveries[i]
		if a.Revision == s.contractRevision && a.Prescription.Handoff {
			p := recovery.Localize(a.Prescription, s.language())
			next = s.pick("다음 행동: ", "Next action: ") + p.Action + s.pick("\n종료 조건: ", "\nStop when: ") + p.StopCondition
			break
		}
	}
	b.WriteString(next)
	if len(s.rb.agentHash) > 0 {
		b.WriteString(s.pick("\nAI가 바꾼 파일을 "+s.rollbackBasis()+"으로 되돌리려면 /samcheonpo:rollback 으로 먼저 미리 볼 수 있습니다.", "\nTo restore the files the AI changed ("+s.rollbackBasis()+"), preview it first with /samcheonpo:rollback."))
	}
	return b.String()
}

func readFile(p string) ([]byte, error) { return os.ReadFile(p) }

// requestVsNow is called with s.mu held. It quotes what the user asked for
// next to what the agent is doing now, in plain words, so a non-developer can
// see a drift without reading code.
func (s *Session) requestVsNow() string {
	request := strings.Join(strings.Fields(s.eng.LatestRequest()), " ")
	if r := []rune(request); len(r) > 120 {
		request = string(r[:120]) + "…"
	}
	var b strings.Builder
	if request != "" {
		fmt.Fprintf(&b, s.pick("요청한 일: \"%s\"", "Requested: \"%s\""), request)
		if n := len(s.eng.Requests); n > 0 {
			fmt.Fprintf(&b, s.pick(" (이전 요청 %d개 포함)", " (including %d earlier requests)"), n)
		}
		b.WriteString("\n")
	}
	if _, missing := s.eng.TargetStatus(s.eng.RequestText()); len(missing) > 0 {
		fmt.Fprintf(&b, s.pick("요청에 적힌 대상 중 아직 어떤 변경에도 없는 것: %s\n", "Named in the request but not in any change yet: %s\n"), strings.Join(missing, ", "))
	}
	var files, outside []string
	seen := map[string]bool{}
	var lastCmd string
	evs := s.eng.St.Events
	for i := len(evs) - 1; i >= 0 && len(files) < 5; i-- {
		ev := evs[i]
		if ev.Kind != event.KindTool {
			continue
		}
		if lastCmd == "" && ev.Tool == event.ToolShell && ev.Cmd != "" {
			lastCmd = ev.Cmd
		}
		if ev.Category != event.CatProduce {
			continue
		}
		for _, p := range ev.Paths {
			if seen[p] || len(files) >= 5 {
				continue
			}
			seen[p] = true
			files = append(files, p)
			if in, known := s.eng.InScope(p); known && !in {
				outside = append(outside, p)
			}
		}
	}
	switch {
	case len(files) == 0 && lastCmd == "":
		b.WriteString(s.pick("지금 하는 일: 아직 파일을 바꾸거나 명령을 실행하지 않았다.\n", "Now: no file changed and no command run yet.\n"))
	case len(files) == 0:
		fmt.Fprintf(&b, s.pick("지금 하는 일: 파일은 바꾸지 않았고 마지막 명령은 `%s`이다.\n", "Now: no file changed, and the last command is `%s`.\n"), short(lastCmd, 60))
	default:
		fmt.Fprintf(&b, s.pick("지금 하는 일: 최근에 %s를 바꿨다", "Now: recently changed %s"), strings.Join(files, ", "))
		if lastCmd != "" {
			fmt.Fprintf(&b, s.pick(", 마지막 명령은 `%s`", ", and the last command is `%s`"), short(lastCmd, 60))
		}
		b.WriteString(".\n")
	}
	if len(outside) > 0 {
		fmt.Fprintf(&b, s.pick("요청 범위 밖으로 보이는 변경: %s. 의도한 변경이 아니라면 방향을 다시 알려 주면 된다.\n", "Changes that look outside the request: %s. If they are unintended, give it the direction again.\n"), strings.Join(outside, ", "))
	}
	return b.String()
}

func short(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
