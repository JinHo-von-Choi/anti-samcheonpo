package live

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/contract"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/fp"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/pathnorm"
)

type approvalRequest struct {
	Command CommandInput `json:"command"`
	Grant   string       `json:"grant,omitempty"`
}

type approval struct {
	digest  string
	expires time.Time
	session *Session
}

type approvalStore struct {
	mu      sync.Mutex
	entries map[string]approval
}

func approvalRequired(in CommandInput) bool {
	switch in.Name {
	case "agent", "request", "card", "summary", "status", "effects":
		return false
	case "rollback":
		for _, arg := range strings.Fields(in.Arg) {
			if arg == "apply" {
				return true
			}
		}
		return false
	}
	return true
}

func (s *approvalStore) issue(session *Session, digest string, now time.Time) (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	token := hex.EncodeToString(raw[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries == nil {
		s.entries = map[string]approval{}
	}
	for id, a := range s.entries {
		if !now.Before(a.expires) {
			delete(s.entries, id)
		}
	}
	if len(s.entries) >= 256 {
		return "", errors.New("too many pending approvals")
	}
	s.entries[fp.Hash(token)] = approval{digest, now.Add(30 * time.Second), session}
	return token, nil
}

func (s *approvalStore) consume(token string, session *Session, digest string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := fp.Hash(token)
	a, ok := s.entries[key]
	delete(s.entries, key)
	return ok && now.Before(a.expires) && a.digest == digest && a.session == session
}

func (d *Daemon) approve(apply bool, req approvalRequest) (string, error) {
	in := req.Command
	if !approvalRequired(in) {
		return "", errors.New("this operation does not require an approval")
	}
	s := d.latest(in.Root, in.Session)
	if s == nil {
		return "", errors.New("approval session is unavailable")
	}
	if in.Root != "" {
		root, err := pathnorm.Absolute(in.Root)
		if err != nil || root != s.Root {
			return "", errors.New("approval workspace does not match the session")
		}
	}
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.Lock()
	revision, stopped := s.contractRevision, s.closed
	task, intentRevision := s.evidenceIdentity()
	s.mu.Unlock()
	if stopped {
		return "", errors.New("approval session is closed")
	}
	authority := ""
	if in.Name == "accept" {
		c, raw, err := contract.Load(s.Root)
		if err != nil {
			return "", err
		}
		if c == nil {
			return "", errors.New("no contract to approve")
		}
		authority = fp.Hash(string(raw))
	}
	in.Root, in.Session = s.Root, s.ID
	b, _ := json.Marshal(in)
	digest := fp.Hash(s.Agent, s.ID, s.Root, strconv.FormatUint(revision, 10), task,
		strconv.FormatUint(intentRevision, 10), authority, string(b))
	now := time.Now()
	if !apply {
		return d.approvals.issue(s, digest, now)
	}
	if !d.approvals.consume(req.Grant, s, digest, now) {
		return "", errors.New("approval expired, used or no longer matches the operation")
	}
	return d.commandSession(s, in, &authority)
}

// RequestCommand follows the negotiated control protocol. Older local
// daemons keep their single-request command flow.
func RequestCommand(query func(string, any, time.Duration) (string, string, bool), in CommandInput, timeout time.Duration) (string, string, bool) {
	if approvalRequired(in) {
		mode, _, ok := query("ControlStatus", struct{}{}, time.Second)
		if ok && mode == "separate_linux_uid" {
			req := approvalRequest{Command: in}
			grant, problem, ok := query("PrepareApproval", req, 3*time.Second)
			if !ok || problem != "" {
				return "", problem, ok
			}
			req.Grant = grant
			return query("ApplyApproval", req, timeout)
		}
	}
	return query("Command", in, timeout)
}
