package install

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGitHookKeepsTheRepositorysOwnHook(t *testing.T) {
	dir := t.TempDir()
	if err := exec.Command("git", "-C", dir, "init", "-q").Run(); err != nil {
		t.Skip("git not available")
	}
	own := filepath.Join(dir, ".git", "hooks", "commit-msg")
	if err := os.WriteFile(own, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	say := func(string) {}
	if err := InstallGitHook("/opt/samcheonpo", dir, say); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(own)
	if !strings.Contains(string(b), gitHookMark) || !fileExists(filepath.Join(dir, ".git", "hooks", gitHookPrev)) {
		t.Fatalf("the repository's hook moves aside and runs first: %s", b)
	}
	if err := InstallGitHook("/opt/samcheonpo", dir, say); err != nil {
		t.Fatalf("installing again replaces only its own hook: %v", err)
	}
	if err := UninstallGitHook(dir, say); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(own); string(b) != "#!/bin/sh\nexit 0\n" {
		t.Fatalf("uninstall puts the repository's hook back: %q", b)
	}
}
