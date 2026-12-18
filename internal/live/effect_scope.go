package live

import (
	"errors"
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
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/procgroup"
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

const (
	scriptLimit       = 64 << 10
	scriptUnavailable = "script_unavailable"
)

// A path can change between Stat and Open. Never wait for a pipe writer
// or classify bytes from a different file as the inspected script.
func readEffectScript(root *os.Root, rel string, expected os.FileInfo) ([]byte, error) {
	f, err := procgroup.OpenFileForInspection(root, rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > scriptLimit || !os.SameFile(expected, st) || expected.Size() != st.Size() || !expected.ModTime().Equal(st.ModTime()) {
		return nil, errors.New("script changed before inspection")
	}
	body, err := io.ReadAll(io.LimitReader(f, scriptLimit+1))
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if int64(len(body)) != st.Size() || after.Size() != st.Size() || !after.ModTime().Equal(st.ModTime()) {
		return nil, errors.New("script changed during inspection")
	}
	return body, nil
}

// The descriptor can still refer to the old inode after a rename. Check
// the original invocation path as well, including any workspace aliases.
func scriptPathMatches(source, resolved string, expected os.FileInfo) bool {
	current, err := filepath.EvalSymlinks(source)
	if err != nil || current != resolved {
		return false
	}
	st, err := os.Stat(current)
	return err == nil && st.Mode().IsRegular() && os.SameFile(st, expected) &&
		st.Size() == expected.Size() && st.ModTime().Equal(expected.ModTime())
}

// A bare command is resolved by the host's PATH, which the hook does not
// supply. An interpreter's script operand is instead a path relative to cwd.
func localScriptPath(w []string) string {
	if len(w) > 0 && w[0] == "sudo" {
		w = w[1:]
	}
	if len(w) == 0 {
		return ""
	}
	shell := pathnorm.CommandBase(w[0])
	if !shellWrappers[shell] {
		if filepath.Base(w[0]) == w[0] {
			return ""
		}
		return w[0]
	}
	w = w[1:]
	noexec := false
	for len(w) > 0 {
		arg := w[0]
		w = w[1:]
		if arg == "--" {
			if noexec || len(w) == 0 {
				return ""
			}
			return w[0]
		}
		if !strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "+") {
			if noexec {
				return ""
			}
			return arg
		}
		if arg == "-" || arg == "--command" || strings.EqualFold(arg, "-command") {
			return ""
		}
		if shell == "pwsh" || shell == "powershell" {
			if strings.EqualFold(arg, "-c") || strings.EqualFold(arg, "-encodedcommand") {
				return ""
			}
			continue
		}
		short := !strings.HasPrefix(arg, "--")
		if short && arg[0] == '-' && strings.ContainsAny(arg, "cs") {
			return "" // command string or standard input
		}
		if short && strings.Contains(arg, "n") {
			noexec = arg[0] == '-'
		}
		if arg == "--rcfile" || arg == "--init-file" || short && strings.HasSuffix(strings.ToLower(arg), "o") {
			if len(w) == 0 {
				return ""
			}
			if short && w[0] == "noexec" {
				noexec = arg[0] == '-'
			}
			w = w[1:]
		}
	}
	return ""
}

// Only inspect small, regular workspace scripts. A mention of a script
// in another command does not require opening the workspace.
func (s *Session) scriptEffects(cwd, cmd string) ([]classify.Effect, string) {
	var effects []classify.Effect
	var hashes []string
	var root *os.Root
	var physical string
	unavailable := false
	markUnavailable := func() {
		if !unavailable {
			effects = append(effects, classify.Effect{Kind: scriptUnavailable, Target: "script", Uncertain: true})
			unavailable = true
		}
	}
	inspected := 0
	runnable := classify.RunnableText(cmd)
	knownDir := true
	for i, seg := range shellSegments(runnable) {
		w := shellWords(seg)
		if len(w) > 0 && (w[0] == "cd" || w[0] == "pushd" || w[0] == "popd") {
			// Only a literal leading cd joined with && establishes a directory
			// unconditionally for the next command. Other branches can diverge.
			knownDir = i == 0 && w[0] == "cd" && len(w) == 2 &&
				strings.HasPrefix(runnable, seg+"&&") && !strings.Contains(runnable, "||") &&
				w[1] != "" && !strings.HasPrefix(w[1], "-") && !strings.ContainsAny(w[1], "$~*?[]{}")
			if knownDir {
				if filepath.IsAbs(w[1]) {
					cwd = w[1]
				} else {
					cwd = filepath.Join(cwd, w[1])
				}
			}
			continue
		}
		source := localScriptPath(w)
		if !strings.HasSuffix(source, ".sh") {
			continue
		}
		if inspected == 4 {
			effects = append(effects, classify.Effect{Kind: "nested", Uncertain: true})
			break
		}
		inspected++
		if !knownDir && !filepath.IsAbs(source) {
			markUnavailable()
			continue
		}
		if root == nil {
			var err error
			physical, err = filepath.EvalSymlinks(s.Root)
			if err != nil {
				markUnavailable()
				break
			}
			root, err = os.OpenRoot(physical)
			if err != nil {
				markUnavailable()
				break
			}
			defer root.Close()
		}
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
			markUnavailable()
			continue
		}
		rel, err = filepath.Rel(physical, file)
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}
		st, err := root.Stat(rel)
		if err != nil {
			markUnavailable()
			continue
		}
		if !st.Mode().IsRegular() || st.Size() > scriptLimit {
			markUnavailable()
			continue
		}
		body, err := readEffectScript(root, rel, st)
		if err != nil || !scriptPathMatches(source, file, st) {
			markUnavailable()
			continue
		}
		hashes = append(hashes, fp.Hash(file, string(body)))
		effects = append(effects, classify.Effects(string(body))...)
	}
	return effects, fp.Hash(hashes...)
}
