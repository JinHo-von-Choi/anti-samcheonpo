//go:build unix

package live

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestScriptEffectsUnderSymlinkedRoot(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "project")
	alias := filepath.Join(parent, "alias")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(parent, "outside.sh")
	for _, path := range []string{filepath.Join(root, "action.sh"), outside} {
		if err := os.WriteFile(path, []byte(fixtureGrow), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape.sh")); err != nil {
		t.Fatal(err)
	}
	s := &Session{Root: alias}
	var fingerprint string
	for _, cwd := range []string{alias, real} {
		effects, hash := s.scriptEffects(cwd, "sh action.sh")
		if len(effects) == 0 || hash == "" || fingerprint != "" && hash != fingerprint {
			t.Fatalf("inconsistent workspace script under %q", cwd)
		}
		fingerprint = hash
		for _, cmd := range []string{"sh escape.sh", "sh ../outside.sh"} {
			if effects, _ := s.scriptEffects(cwd, cmd); len(effects) != 0 {
				t.Errorf("read outside workspace via %q", cmd)
			}
		}
	}
}

func TestScriptPathReplacedDuringInspection(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "action.sh")
	replacement := filepath.Join(dir, "replacement.sh")
	for _, path := range []string{name, replacement} {
		if err := os.WriteFile(path, []byte("exit 0\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	resolved, err := filepath.EvalSymlinks(name)
	if err != nil {
		t.Fatal(err)
	}
	expected, err := os.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	if !scriptPathMatches(name, resolved, expected) {
		t.Fatal("unchanged script rejected")
	}
	if err := os.Rename(replacement, name); err != nil {
		t.Fatal(err)
	}
	if scriptPathMatches(name, resolved, expected) {
		t.Fatal("the invocation now points to another file")
	}
}

func TestScriptReplacedByPipeDoesNotWaitForWriter(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const name = "action.sh"
	if err := root.WriteFile(name, []byte(fixtureGrow), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := root.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Rename(name, "original.sh"); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, name), 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := readEffectScript(root, name, before)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a pipe replaced the inspected script")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("inspection waited for a pipe writer")
	}
}
