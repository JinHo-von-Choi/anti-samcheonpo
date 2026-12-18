package live

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/classify"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/fp"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/pathnorm"
)

// Only the control channel grants execution. Restart loses this permission
// but preserves the durable reservation for reconciliation.
type effectGrants struct {
	mu      sync.Mutex
	expires map[string]time.Time
}

func (g *effectGrants) put(id string, until time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.expires == nil {
		g.expires = map[string]time.Time{}
	}
	for k, t := range g.expires {
		if !time.Now().Before(t) {
			delete(g.expires, k)
		}
	}
	g.expires[id] = until
}
func (g *effectGrants) has(id string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return time.Now().Before(g.expires[id])
}
func (g *effectGrants) drop(id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.expires, id)
}

func readOnlyShell(cmd string) bool { return readScope(cmd, 0) }

func readScope(cmd string, depth int) bool {
	if depth > 4 || strings.TrimSpace(cmd) == "" {
		return false
	}
	if strings.ContainsAny(cmd, ">$\x60") {
		return false
	}
	for _, seg := range shellSegments(cmd) {
		w := shellWords(seg)
		if len(w) == 0 {
			continue
		}
		for _, x := range w {
			if x == "--pre" || strings.HasPrefix(x, "--pre=") || strings.HasPrefix(x, "--output") || strings.HasPrefix(x, "--ext-diff") || strings.HasPrefix(x, "--set") {
				return false
			}
		}
		switch pathnorm.CommandBase(w[0]) {
		case "ssh":
			if len(w) < 3 || strings.HasPrefix(w[1], "-") || !readScope(strings.Join(w[2:], " "), depth+1) {
				return false
			}
		case "sudo":
			if len(w) < 2 || strings.HasPrefix(w[1], "-") || !readScope(strings.Join(w[1:], " "), depth+1) {
				return false
			}
		case "git":
			if len(w) < 2 {
				return false
			}
			switch w[1] {
			case "status", "show", "diff", "log", "rev-parse", "ls-files":
			default:
				return false
			}
		case "cat", "ls", "head", "tail", "grep", "rg", "wc", "pwd", "stat", "df", "du", "findmnt", "lsblk", "lsattr", "pvs", "vgs", "lvs", "date", "uptime", "uname", "free":
		case "mdadm":
			if len(w) < 2 || w[1] != "--detail" && w[1] != "--examine" && w[1] != "-D" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// Read the current namespace only. A directory can contain a second mount
// even if the paths of both the root and the directory are unchanged.
func mountState(root, target string) (bool, string) {
	if runtime.GOOS != "linux" {
		return false, ""
	}
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return true, "unavailable"
	}
	return relevantMounts(root, target, string(data))
}
func containsMount(target, data string) bool {
	b, _ := relevantMounts(target, target, data)
	return b
}
func relevantMounts(root, target, data string) (bool, string) {
	var ids []string
	for _, line := range strings.Split(data, "\n") {
		f := strings.Fields(line)
		if len(f) < 5 {
			continue
		}
		mount := f[4]
		if strings.Contains(mount, "\\") {
			if decoded, err := strconv.Unquote("\"" + mount + "\""); err == nil {
				mount = decoded
			}
		}
		child, _ := filepath.Rel(target, mount)
		ancestor, _ := filepath.Rel(mount, target)
		inRoot, _ := filepath.Rel(root, mount)
		if filepath.IsLocal(child) || filepath.IsLocal(ancestor) && filepath.IsLocal(inRoot) && inRoot != "." {
			ids = append(ids, line)
		}
	}
	return len(ids) > 0, strings.Join(ids, "\n")
}

// Inspect only small, regular workspace scripts. Never follow the script to
// a different workspace or execute it while classifying an invocation.
func (s *Session) scriptEffects(cwd, cmd string) ([]classify.Effect, string) {
	const limit = 64 << 10
	var effects []classify.Effect
	var hashes []string
	// The host may name a workspace by its alias or its physical path.
	// Compare resolved scripts to the physical root and constrain the open
	// to that same directory even if a link changes after resolution.
	physical, err := filepath.EvalSymlinks(s.Root)
	if err != nil {
		return nil, fp.Hash()
	}
	root, err := os.OpenRoot(physical)
	if err != nil {
		return nil, fp.Hash()
	}
	defer root.Close()
	for _, seg := range shellSegments(cmd) {
		w := shellWords(seg)
		if len(w) == 0 {
			continue
		}
		if w[0] == "sudo" {
			w = w[1:]
		}
		if len(w) == 0 {
			continue
		}
		if shellWrappers[pathnorm.CommandBase(w[0])] {
			w = w[1:]
		}
		if len(w) == 0 || !strings.HasSuffix(w[0], ".sh") {
			continue
		}
		source := w[0]
		if !filepath.IsAbs(source) {
			source = filepath.Join(cwd, source)
		}
		rel, err := filepath.Rel(s.Root, source)
		if err != nil || !filepath.IsLocal(rel) {
			rel, err = filepath.Rel(physical, source)
		}
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}
		file, err := filepath.EvalSymlinks(source)
		if err != nil {
			continue
		}
		rel, err = filepath.Rel(physical, file)
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}
		st, err := root.Stat(rel)
		if err != nil || !st.Mode().IsRegular() || st.Size() > limit {
			continue
		}
		stream, err := root.Open(rel)
		if err != nil {
			continue
		}
		body, err := io.ReadAll(io.LimitReader(stream, limit+1))
		stream.Close()
		if err != nil || len(body) > limit {
			continue
		}
		hashes = append(hashes, fp.Hash(file, string(body)))
		effects = append(effects, classify.Effects(string(body))...)
		if len(hashes) == 4 {
			effects = append(effects, classify.Effect{Kind: "nested", Uncertain: true})
			break
		}
	}
	return effects, fp.Hash(hashes...)
}
