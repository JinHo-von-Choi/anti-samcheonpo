//go:build unix

package live

import (
	"os"
	"path/filepath"
	"testing"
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
