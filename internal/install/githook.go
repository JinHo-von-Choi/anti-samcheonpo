package install

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/lang"
)

// gitHookMark identifies the commit-msg hook samcheonpo writes.
const gitHookMark = "# samcheonpo commit-msg"

// gitHookPrev is where a repository's own commit-msg hook moves, so the
// samcheonpo hook can run it first.
const gitHookPrev = "commit-msg.samcheonpo-prev"

// gitHooksDir is the hooks folder git uses for the repository at dir,
// honoring a worktree and a repository-level core.hooksPath.
func gitHooksDir(dir string) (string, error) {
	cmd := exec.Command("git", "rev-parse", "--git-path", "hooks")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s", lang.T("git 저장소가 아니다"))
	}
	p := strings.TrimSpace(string(out))
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	return p, nil
}

func gitHookScript(bin string) string {
	bin = strings.ReplaceAll(filepath.ToSlash(bin), "'", `'\''`)
	return "#!/bin/sh\n" + gitHookMark + "\n" +
		"prev=\"$(dirname \"$0\")/" + gitHookPrev + "\"\n" +
		"if [ -x \"$prev\" ]; then \"$prev\" \"$@\" || exit $?; fi\n" +
		"exec '" + bin + "' lint-message \"$1\"\n"
}

// InstallGitHook puts a commit-msg hook in the repository at dir that checks
// the message with `samcheonpo lint-message`. A commit-msg hook the
// repository already has keeps running, before the check.
func InstallGitHook(bin, dir string, out func(string)) error {
	hooks, err := gitHooksDir(dir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		return err
	}
	target := filepath.Join(hooks, "commit-msg")
	if b, err := os.ReadFile(target); err == nil && !strings.Contains(string(b), gitHookMark) {
		prev := filepath.Join(hooks, gitHookPrev)
		if _, err := os.Stat(prev); err == nil {
			return fmt.Errorf(lang.T("%s와 %s가 모두 있어 어느 쪽도 덮어쓰지 않는다"), target, prev)
		}
		if err := os.Rename(target, prev); err != nil {
			return err
		}
		out(fmt.Sprintf(lang.T("기존 commit-msg 훅은 %s로 옮겨 먼저 실행한다"), prev))
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.WriteFile(target, []byte(gitHookScript(bin)), 0o755); err != nil {
		return err
	}
	out(fmt.Sprintf(lang.T("commit-msg 훅을 설치했다: %s"), target))
	return nil
}

// UninstallGitHook removes the samcheonpo commit-msg hook and puts back the
// hook it moved aside.
func UninstallGitHook(dir string, out func(string)) error {
	hooks, err := gitHooksDir(dir)
	if err != nil {
		return err
	}
	target := filepath.Join(hooks, "commit-msg")
	b, err := os.ReadFile(target)
	if err != nil || !strings.Contains(string(b), gitHookMark) {
		out(lang.T("삼천포 commit-msg 훅이 없다"))
		return nil
	}
	if err := os.Remove(target); err != nil {
		return err
	}
	if prev := filepath.Join(hooks, gitHookPrev); fileExists(prev) {
		if err := os.Rename(prev, target); err != nil {
			return err
		}
		out(lang.T("기존 commit-msg 훅을 되돌렸다"))
	}
	out(fmt.Sprintf(lang.T("commit-msg 훅을 지웠다: %s"), target))
	return nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
