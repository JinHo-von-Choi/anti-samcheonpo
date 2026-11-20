package detect

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// MetaPrivate is a detail of the writer's own machine in text other people
// read: a path under the writer's home or an agent's scratch folder, an
// address on a private network, the machine's name, or a line crediting an
// AI tool. A reader of the project cannot look any of it up, and it tells
// them about the writer, not the project.
const MetaPrivate = "private_context"

// machine is what identifies the computer samcheonpo runs on.
type machine struct {
	home string // home folder, slash-separated
	user string // the home folder's last element
	host string // short host name, lower case
}

var (
	machineOnce sync.Once
	thisMachine machine
)

func localMachine() machine {
	machineOnce.Do(func() {
		if h, err := os.UserHomeDir(); err == nil && len(h) > 1 {
			thisMachine.home = strings.TrimRight(filepath.ToSlash(h), "/")
			thisMachine.user = filepath.Base(h)
		}
		if h, err := os.Hostname(); err == nil {
			h, _, _ = strings.Cut(strings.ToLower(h), ".")
			thisMachine.host = h
		}
	})
	return thisMachine
}

// genericHosts are host names that also name a system or a role, so a
// reader sees them as words, not as one machine.
var genericHosts = map[string]bool{"localhost": true, "ubuntu": true, "debian": true, "fedora": true, "arch": true, "linux": true,
	"raspberrypi": true, "desktop": true, "laptop": true, "server": true, "host": true, "macbook": true, "pc": true, "dev": true, "main": true}

// genericUsers are home folder names used as placeholders in examples.
var genericUsers = map[string]bool{"user": true, "username": true, "you": true, "me": true, "name": true, "runner": true, "root": true, "example": true}

var (
	privPathRe    = regexp.MustCompile(`(?:[A-Za-z]:)?[\\/][^\s"'` + "`" + `<>()\[\]{},;]+`)
	privateIPRe   = regexp.MustCompile(`\b(?:10\.\d{1,3}\.\d{1,3}\.\d{1,3}|192\.168\.\d{1,3}\.\d{1,3}|172\.(?:1[6-9]|2\d|3[01])\.\d{1,3}\.\d{1,3})\b`)
	innerHostRe   = regexp.MustCompile(`(?i)\b[a-z0-9][a-z0-9-]*(?:\.[a-z0-9-]+)*\.(?:local|lan|internal|home\.arpa)\b`)
	agentTempRe   = regexp.MustCompile(`(?i)(?:^|/)tmp/claude-\d+|/\.claude/projects/|/\.codex/sessions/`)
	attributionRe = regexp.MustCompile(`(?i)^\s*co-authored-by:.*\b(claude|codex|gemini|copilot|cursor|chatgpt|gpt-?\d|anthropic|openai|devin|aider)\b|(?i)\bgenerated (?:with|by) \[?(claude|codex|chatgpt|copilot|gemini|cursor|an? ai)\b`)
)

// PrivateDetails returns the lines of a published text that carry a private
// detail of the machine samcheonpo runs on. A string the project already
// carries in its tracked files is the project's own (an example path a
// document explains), and is left alone.
func (e *Engine) PrivateDetails(text string) []MetaHit {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	m := localMachine()
	var out []MetaHit
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if attributionRe.MatchString(line) {
			// a credit line is never the project's content, wherever it is
			out = append(out, MetaHit{Kind: MetaPrivate, Sentence: clip(line, 90)})
			continue
		}
		token, fix := e.privateToken(line, m)
		if token == "" || e.tracked(token) {
			continue
		}
		out = append(out, MetaHit{Kind: MetaPrivate, Sentence: clip(line, 90), Fix: fix})
	}
	return out
}

// privateToken finds the first private detail in a line. fix is the line
// with a path inside the project made relative, or "" when the detail has
// no public form and the line should go.
func (e *Engine) privateToken(line string, m machine) (token, fix string) {
	for _, p := range privPathRe.FindAllString(line, -1) {
		slash := strings.ReplaceAll(p, `\`, "/")
		if agentTempRe.MatchString(slash) {
			return p, ""
		}
		if !privatePath(slash, m) {
			continue
		}
		if rel := e.rootRel(slash); rel != "" {
			return p, strings.Replace(line, p, rel, 1)
		}
		return p, ""
	}
	if loc := privateIPRe.FindStringIndex(line); loc != nil && standalone(line, loc) {
		return line[loc[0]:loc[1]], ""
	}
	for _, loc := range innerHostRe.FindAllStringIndex(line, -1) {
		if standalone(line, loc) {
			return line[loc[0]:loc[1]], ""
		}
	}
	if m.host != "" && !genericHosts[m.host] && len(m.host) >= 4 {
		low := strings.ToLower(line)
		if loc := wordIndex(low, m.host); loc != nil {
			return low[loc[0]:loc[1]], ""
		}
	}
	return "", ""
}

// privatePath reports a path under this machine's home folder, or under a
// home folder named after this machine's user.
func privatePath(p string, m machine) bool {
	if m.home != "" && (p == m.home || strings.HasPrefix(p, m.home+"/")) {
		return true
	}
	if m.user == "" || genericUsers[strings.ToLower(m.user)] {
		return false
	}
	lower := strings.ToLower(p)
	user := strings.ToLower(m.user)
	for _, base := range []string{"/home/", "/users/", "c:/users/"} {
		if i := strings.Index(lower, base+user); i >= 0 {
			rest := lower[i+len(base)+len(user):]
			if rest == "" || rest[0] == '/' {
				return true
			}
		}
	}
	return false
}

// rootRel is a path inside the project as the project names it.
func (e *Engine) rootRel(p string) string {
	if e.Root == "" {
		return ""
	}
	root := strings.TrimRight(filepath.ToSlash(e.Root), "/")
	if strings.HasPrefix(p, root+"/") {
		return strings.TrimPrefix(p, root+"/")
	}
	return ""
}

// standalone reports a match not glued to more of a word, a version number
// or a file name: "1.10.0.1" and "settings.local.json" are not addresses.
func standalone(s string, loc []int) bool {
	if loc[0] > 0 {
		switch c := s[loc[0]-1]; {
		case c == '.' || c == '/' || c == '~' || c == '-' || c == '_' || c == 'v' || c >= '0' && c <= '9':
			return false
		}
	}
	if loc[1] < len(s) {
		switch c := s[loc[1]]; {
		case c == '.' && loc[1]+1 < len(s) && s[loc[1]+1] != ' ', c == '/' || c == '-' || c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
			return false
		}
	}
	return true
}

// wordIndex finds w in s as a whole word.
func wordIndex(s, w string) []int {
	for from := 0; ; {
		i := strings.Index(s[from:], w)
		if i < 0 {
			return nil
		}
		i += from
		loc := []int{i, i + len(w)}
		if standalone(s, loc) {
			return loc
		}
		from = i + 1
	}
}

// tracked reports a string the project's tracked files already carry.
func (e *Engine) tracked(s string) bool {
	return e.Tracked != nil && e.Tracked(s)
}
