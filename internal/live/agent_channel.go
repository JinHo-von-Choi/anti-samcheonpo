package live

import (
	"bufio"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/contract"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/pathnorm"
)

// AgentChannel admits hooks from a Linux account separate from the daemon user.
type AgentChannel struct {
	Socket string
	Root   string
	UID    int
}

func (a *AgentChannel) validate() error {
	if *a == (AgentChannel{}) {
		return nil
	}
	if runtime.GOOS != "linux" || os.Getuid() <= 0 || os.Getuid() != os.Geteuid() || a.UID <= 0 || a.UID == os.Getuid() {
		return errors.New("an isolated channel requires distinct non-root Linux agent and daemon users")
	}
	if !filepath.IsAbs(a.Socket) || filepath.Clean(a.Socket) != a.Socket || a.Socket == SocketPath() ||
		!filepath.IsAbs(a.Root) {
		return errors.New("the agent socket and workspace need explicit absolute paths")
	}
	root, err := pathnorm.Absolute(a.Root)
	if err != nil {
		return err
	}
	if !trustedDirectoryTree(root, true) || !ownedSocketDirectory(contract.Dir(root)) ||
		!ownedControlFile(contract.Path(root)) || !ownedControlFile(filepath.Join(contract.Dir(root), "contract.state.json")) {
		return errors.New("the isolated workspace must have a daemon-owned root and a protected .samcheonpo directory and contract")
	}
	a.Root = root
	return nil
}

func (a AgentChannel) listen() (net.Listener, error) {
	// A predictable endpoint is usable only in a daemon-owned directory.
	parent := filepath.Dir(a.Socket)
	if !trustedDirectoryTree(parent, true) || !ownedSocketDirectory(parent) {
		return nil, errors.New("the agent socket directory must belong to the daemon user and exclude group and other writes")
	}
	// Listen fails if the name already exists. The daemon never removes an
	// existing entry on this channel.
	ln, err := net.Listen("unix", a.Socket)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(a.Socket, 0666); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

func (a AgentChannel) sanitize(req *Request) bool {
	if req.Event == "Ping" {
		return true
	}
	if req.Agent != "" && req.Agent != "claude" && req.Agent != "codex" {
		return false
	}
	switch req.Event {
	case "SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse",
		"PostToolUseFailure", "Stop", "SessionEnd", "PreCompact", "PostCompact", "Notification":
	default:
		return false
	}
	var payload map[string]json.RawMessage
	if json.Unmarshal(req.Payload, &payload) != nil {
		return false
	}
	var cwd string
	if json.Unmarshal(payload["cwd"], &cwd) != nil || !filepath.IsAbs(cwd) {
		return false
	}
	actual, err := pathnorm.Absolute(cwd)
	if err != nil || actual != a.Root {
		return false
	}
	// Transcript paths supplied by the agent are outside the authority of
	// the event channel. Only inline hook observations cross this boundary.
	for key := range payload {
		switch strings.ToLower(key) {
		case "transcript_path", "parent_transcript_path", "agent_transcript_path":
			delete(payload, key)
		}
	}
	payload["cwd"], _ = json.Marshal(a.Root)
	req.Payload, _ = json.Marshal(payload)
	return true
}

func controlEvent(event string) bool {
	switch event {
	case "Ping", "ControlStatus", "ObservationStatus", "AgentStatus", "Shutdown",
		"Statusline", "HUD", "HUDStream", "Command", "PrepareApproval", "ApplyApproval":
		return true
	default:
		return false
	}
}

func readSocketLine(r *bufio.Reader, limit int) ([]byte, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		if len(part) > limit-len(line) {
			return nil, errors.New("hook message exceeds the protocol limit")
		}
		if len(line) == 0 && err != bufio.ErrBufferFull {
			return part, err
		}
		line = append(line, part...)
		if err != bufio.ErrBufferFull {
			return line, err
		}
	}
}
