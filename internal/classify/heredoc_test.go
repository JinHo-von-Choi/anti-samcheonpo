package classify

import (
	"strings"
	"testing"
)

// Python that writes through a name or a small helper still names the files
// it writes, so the call counts as a change of those files.
func TestPythonWritesThroughNamesAndHelpers(t *testing.T) {
	cmd := "python3 - <<'EOF'\np='internal/live/session.go'\ns=open(p).read()\nopen(p,'w').write(s)\ndef edit(path, old, new):\n    s=open(path).read(); open(path,'w').write(s.replace(old,new,1))\nedit('internal/live/hooks.go','a','b')\nEOF"
	got := HeredocWrites(cmd)
	want := map[string]bool{"internal/live/session.go": true, "internal/live/hooks.go": true}
	if len(got) != len(want) {
		t.Fatalf("writes %v", got)
	}
	for _, p := range got {
		if !want[p] {
			t.Fatalf("writes %v", got)
		}
	}
}

// A here-document handed to a local shell is run, so its commands stay in
// the command the shell runs; one handed to another program does not.
func TestShellHeredocBodyIsRun(t *testing.T) {
	if got := OuterCommand("bash <<'EOF'\ngo test ./...\nEOF"); !strings.Contains(got, "go test ./...") {
		t.Fatalf("a shell body was dropped: %q", got)
	}
	if got := OuterCommand("cat > notes.md <<'EOF'\ngo test ./...\nEOF"); strings.Contains(got, "go test") {
		t.Fatalf("a file body was kept: %q", got)
	}
}
