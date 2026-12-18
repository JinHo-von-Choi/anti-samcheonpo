package verification

import (
	"path"
	"path/filepath"
	"strings"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/pathnorm"
)

// judgedPrograms are the programs CoversPath relates to changed paths.
var judgedPrograms = map[string]bool{"go": true, "pytest": true, "pytest-3": true, "python": true, "python3": true, "node": true, "ruby": true, "cargo": true, "npm": true, "pnpm": true, "yarn": true, "bun": true}

// Coverage holds only command scope. Success and the current file revision
// are evaluated separately for each result.
type Coverage struct {
	program, command string
	args, targets    []string
}

func fields(command string) []string {
	if strings.ContainsAny(command, ";|&`\n<>") || strings.Contains(command, "$(") {
		return nil
	}
	f := strings.Fields(command)
	for len(f) > 0 && assignment(f[0]) {
		f = f[1:]
	}
	if len(f) > 0 && path.Base(f[0]) == "env" {
		f = f[1:]
		for len(f) > 0 && assignment(f[0]) {
			f = f[1:]
		}
	}
	return f
}

func assignment(s string) bool {
	name, _, found := strings.Cut(s, "=")
	if !found || name == "" {
		return false
	}
	for i, c := range name {
		if !(c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || i > 0 && c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// Judges reports whether a command's scope can be related to changed paths.
func Judges(command string) bool {
	f := fields(command)
	return len(f) > 0 && judgedPrograms[path.Base(f[0])]
}

// ParseCoverage parses a single command without interpreting shell composition.
func ParseCoverage(command string) Coverage {
	f := fields(command)
	if len(f) == 0 {
		return Coverage{}
	}
	c := Coverage{program: path.Base(f[0]), command: command, args: f[1:]}
	for _, arg := range c.args {
		name, _, _ := strings.Cut(arg, "=")
		switch name {
		case "-list", "--collect-only", "--list", "--no-run", "--help", "-h":
			return Coverage{}
		}
	}
	if (c.program == "python" || c.program == "python3") && len(c.args) >= 2 && c.args[0] == "-m" && c.args[1] == "pytest" {
		c.program = "pytest"
		c.args = c.args[2:]
	}
	args := c.args
	switch c.program {
	case "go":
		if len(args) < 1 || args[0] != "test" && args[0] != "vet" && args[0] != "build" {
			return Coverage{}
		}
		args = args[1:]
		for i := 0; i < len(args); i++ {
			a := args[i]
			if strings.HasPrefix(a, "-") {
				if !strings.Contains(a, "=") {
					switch a {
					case "-run", "-skip", "-count", "-timeout", "-tags", "-parallel", "-p", "-coverprofile", "-coverpkg", "-bench", "-benchtime", "-o":
						i++
					}
				}
				continue
			}
			c.targets = append(c.targets, strings.TrimPrefix(a, "./"))
		}
		if len(c.targets) == 0 {
			c.targets = []string{"."}
		}
	case "pytest", "pytest-3":
		for i := 0; i < len(args); i++ {
			a := args[i]
			if strings.HasPrefix(a, "-") {
				if a == "-k" || a == "-m" || a == "-c" {
					i++
				}
				continue
			}
			c.targets = append(c.targets, strings.TrimPrefix(beforeSelector(a), "./"))
		}
	}
	return c
}

func beforeSelector(a string) string {
	t, _, _ := strings.Cut(a, "::")
	return t
}

// CoversPathAt resolves a changed path from the actual working directory.
func CoversPathAt(command, changed, root, dir string) bool {
	return ParseCoverage(command).CoversAt(changed, root, dir)
}

func (c Coverage) CoversAt(changed, root, dir string) bool {
	if c.program == "" {
		return false
	}
	if root == "" {
		root = "."
	}
	if !pathnorm.IsAbs(changed) {
		if dir == "" || dir == root && filepath.IsAbs(dir) {
			rel := filepath.Clean(changed)
			return !outside(rel) && c.covers(filepath.ToSlash(rel))
		}
		changed = filepath.Join(root, changed)
	}
	if dir == "" {
		dir = root
	} else if !pathnorm.IsAbs(dir) {
		dir = filepath.Join(root, dir)
	}
	rel, err := filepath.Rel(dir, changed)
	return err == nil && !outside(rel) && c.covers(filepath.ToSlash(rel))
}

func outside(rel string) bool {
	return rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// CoversPath describes command scope, not evidence of a successful test.
func CoversPath(command, changed string) bool {
	return ParseCoverage(command).covers(changed)
}

func (c Coverage) covers(changed string) bool {
	p := strings.TrimPrefix(path.Clean(changed), "./")
	dir := path.Dir(p)
	args := c.args
	switch c.program {
	case "go":
		for _, t := range c.targets {
			if t == "..." {
				return strings.HasSuffix(p, ".go") || path.Base(p) == "go.mod" || path.Base(p) == "go.sum"
			}
			if strings.HasSuffix(t, "/...") {
				base := strings.TrimSuffix(t, "/...")
				if dir == base || strings.HasPrefix(dir, base+"/") {
					return true
				}
			}
			if t == dir || t == p {
				return true
			}
		}
	case "pytest", "pytest-3":
		if !strings.HasSuffix(p, ".py") {
			return false
		}
		if len(c.targets) == 0 {
			return true
		}
		for _, t := range c.targets {
			if t == p || t == dir || t == "." || strings.HasPrefix(p, t+"/") {
				return true
			}
		}
	case "python", "python3", "node", "ruby":
		if len(args) >= 2 && args[0] == "-m" && args[1] == "unittest" {
			if len(args) == 2 || len(args) == 3 && (args[2] == "discover" || args[2] == "-v" || args[2] == "-q") {
				return strings.HasSuffix(p, ".py")
			}
		}
		if len(args) > 0 && strings.TrimPrefix(args[0], "./") == p {
			return true
		}
	case "cargo":
		if len(args) > 0 && (args[0] == "test" || args[0] == "check" || args[0] == "build") && !strings.Contains(c.command, " -p ") && !strings.Contains(c.command, "--package") {
			return strings.HasSuffix(p, ".rs") || path.Base(p) == "Cargo.toml" || path.Base(p) == "Cargo.lock"
		}
	case "npm", "pnpm", "yarn", "bun":
		// Root test scripts are project-wide candidates; workspace and selected
		// file invocations cannot stand in for another package's checks.
		if len(args) > 0 && args[0] == "run" {
			args = args[1:]
		}
		if len(args) == 1 && (args[0] == "test" || args[0] == "check" || args[0] == "build" || args[0] == "typecheck") {
			ext := path.Ext(p)
			return ext == ".js" || ext == ".ts" || ext == ".tsx" || ext == ".jsx" || ext == ".vue" || ext == ".svelte" || path.Base(p) == "package.json"
		}
	}
	return false
}
