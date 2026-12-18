package live

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/fp"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/testutil/fsx"
)

func TestShellChangesAreOnlyCandidates(t *testing.T) {
	s := rollbackSession(t)
	path := filepath.Join(s.Root, "notes.txt")
	if err := os.WriteFile(path, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	ev := &event.Event{Tool: event.ToolShell, Cmd: "echo after > notes.txt", ShellWrites: []string{"notes.txt"}}
	ev.ExecFP, _ = fp.ExecFP(ev.Cmd, "")
	// Exercise both deadline paths without charging scheduler delays to the
	// snapshot. The reads and writes still use the real workspace.
	synctest.Test(t, func(t *testing.T) {
		late := *ev
		s.snapshotShellCandidates(&late, time.Now().Add(-time.Second))
		if late.ShellChangeReason != "shell_write_snapshot_budget" || len(late.ShellBefore) != 0 {
			t.Fatalf("expired budget: reason=%q snapshots=%d", late.ShellChangeReason, len(late.ShellBefore))
		}
		s.snapshotShellCandidates(ev, time.Time{})
	})
	if err := os.WriteFile(path, []byte("user or agent"), 0o600); err != nil {
		t.Fatal(err)
	}
	ev.ExitCode = intPtr(1)
	changed, reason := s.shellCandidateChanges(ev.ShellBefore, ev.ShellChangeReason, shellResultKnown(ev))
	if len(changed) != 1 || changed[0] != "notes.txt" || reason != "" {
		t.Fatalf("changed=%v reason=%s", changed, reason)
	}
	if changed, _ := s.shellCandidateChanges(ev.ShellBefore, ev.ShellChangeReason, false); len(changed) != 0 {
		t.Fatalf("failed or background command became evidence: %v", changed)
	}
	if todo, _, _ := s.rollbackPlan(); len(todo) != 0 {
		t.Fatalf("shell change became an automatic restore: %+v", todo)
	}
}

func TestRollbackKeepsUserPermissionChanges(t *testing.T) {
	s := rollbackSession(t)
	write(t, s, "permission", "run.txt", "content")
	path := filepath.Join(s.Root, "run.txt")
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	if got, err := os.Stat(path); err != nil || got.Mode().Perm() == 0o644 {
		t.Skip("filesystem does not preserve POSIX mode changes")
	}
	if todo, skipped, _ := s.rollbackPlan(); len(todo) != 0 || len(skipped) != 1 {
		t.Fatalf("a user permission change must be preserved: todo=%v skipped=%v", todo, skipped)
	}
}

func TestRollbackSkipsObservedShellChangeEvenWhenBytesMatch(t *testing.T) {
	s := rollbackSession(t)
	write(t, s, "owned", "again.txt", "agent")
	// A later shell command changed the file, then other work returned the
	// bytes to the dedicated tool's exact result.
	s.noteShellChanges(&event.Event{Seq: 2, ShellChangeCandidates: []string{"again.txt"}})
	todo, skipped, _ := s.rollbackPlan()
	if len(todo) != 0 || len(skipped) != 1 || skipped[0].Path != "again.txt" {
		t.Fatalf("shell change restored as owned: todo=%v skipped=%v", todo, skipped)
	}
}

func TestRollbackInstallDoesNotClobberOccupiedPath(t *testing.T) {
	s := rollbackSession(t)
	path := filepath.Join(s.Root, "race.txt")
	if err := os.WriteFile(path, []byte("user's new file"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(s.Root)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := writeInRoot(root, "race.txt", []byte("previous"), 0o600); err == nil {
		t.Fatal("destination was overwritten")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "user's new file" {
		t.Fatalf("concurrent file lost: %q %v", got, err)
	}
}

func rollbackSession(t *testing.T) *Session {
	t.Helper()
	t.Setenv("SAMCHEONPO_HOME", t.TempDir())
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &Session{Root: root, ID: "rb"}
}

func write(t *testing.T, s *Session, call, rel, content string) {
	t.Helper()
	in := HookInput{ToolName: "Write", ToolInput: json.RawMessage(`{"content":` + strconvQuote(content) + `}`)}
	s.trackBefore(in, call, []string{rel})
	abs := filepath.Join(s.Root, rel)
	_ = os.MkdirAll(filepath.Dir(abs), 0o755)
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	s.trackAfter(call, []string{rel}, 1)
}

func strconvQuote(s string) string { b, _ := json.Marshal(s); return string(b) }

func applyPlan(t *testing.T, s *Session) string {
	t.Helper()
	preview, _ := s.rollback("")
	m := regexp.MustCompile(`rollback apply ([0-9a-f]{8})`).FindStringSubmatch(preview)
	if m == nil {
		return preview
	}
	out, _ := s.rollback("apply " + m[1])
	return preview + out
}

func TestRollbackNeverLeavesTheProjectThroughLinks(t *testing.T) {
	s := rollbackSession(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "keep.txt"), []byte("outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// the agent writes inside the project, then src is swapped for a link
	write(t, s, "w1", "src/keep.txt", "agent\n")
	_ = os.RemoveAll(filepath.Join(s.Root, "src"))
	fsx.Symlink(t, outside, filepath.Join(s.Root, "src"))
	out := applyPlan(t, s)
	b, _ := os.ReadFile(filepath.Join(outside, "keep.txt"))
	if string(b) != "outside\n" {
		t.Fatalf("a rollback changed a file outside the project: %q\n%s", b, out)
	}
	if !strings.Contains(out, "src/keep.txt: 대상 아님") {
		t.Fatalf("the unreachable file is listed as not covered: %s", out)
	}
}

func TestRollbackSkipsMixedEditsAndListsUntracked(t *testing.T) {
	s := rollbackSession(t)
	write(t, s, "w1", "a.txt", "one\n")
	// a person adds a line, then the agent edits again
	_ = os.WriteFile(filepath.Join(s.Root, "a.txt"), []byte("one\nmine\n"), 0o644)
	write(t, s, "w2", "a.txt", "one\nmine\ntwo\n")
	// a file whose actual result differs from what the tool input implied
	in := HookInput{ToolName: "Write", ToolInput: json.RawMessage(`{"content":"planned\n"}`)}
	s.trackBefore(in, "w3", []string{"b.txt"})
	_ = os.WriteFile(filepath.Join(s.Root, "b.txt"), []byte("something else\n"), 0o644)
	s.trackAfter("w3", []string{"b.txt"}, 3)
	// a file too large to keep
	big := strings.Repeat("x", maxTrackedFile+1)
	_ = os.WriteFile(filepath.Join(s.Root, "big.txt"), []byte(big), 0o644)
	s.trackBefore(HookInput{ToolName: "Write", ToolInput: json.RawMessage(`{"content":"small"}`)}, "w4", []string{"big.txt"})

	out := applyPlan(t, s)
	if got, _ := os.ReadFile(filepath.Join(s.Root, "a.txt")); string(got) != "one\nmine\ntwo\n" {
		t.Fatalf("a file with a person's edit mixed in is never rewritten: %q\n%s", got, out)
	}
	for _, want := range []string{"a.txt: 대상 아님 (AI가 쓴 뒤 다른 편집이 섞여", "b.txt: 대상 아님 (도구 결과와 실제 파일이 달라", "big.txt: 대상 아님 (파일이"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in\n%s", want, out)
		}
	}
}

func TestRollbackRefusesHardLinksAndKeepsBackup(t *testing.T) {
	s := rollbackSession(t)
	write(t, s, "w1", "c.txt", "agent\n")
	if err := os.Link(filepath.Join(s.Root, "c.txt"), filepath.Join(t.TempDir(), "other")); err != nil {
		t.Skip("hard links unsupported here")
	}
	if out := applyPlan(t, s); !strings.Contains(out, "하드링크") {
		t.Fatalf("a hard-linked file is not rewritten: %s", out)
	}
	s2 := rollbackSession(t)
	_ = os.WriteFile(filepath.Join(s2.Root, "d.txt"), []byte("before\n"), 0o644)
	write(t, s2, "w1", "d.txt", "after\n")
	out := applyPlan(t, s2)
	if got, _ := os.ReadFile(filepath.Join(s2.Root, "d.txt")); string(got) != "before\n" || !strings.Contains(out, "백업했다") {
		t.Fatalf("restore with backup: %q\n%s", got, out)
	}
	journals, err := filepath.Glob(filepath.Join(os.Getenv("SAMCHEONPO_HOME"), "backup", "rollback", s2.ID, "*", "journal.jsonl"))
	if err != nil || len(journals) != 1 {
		t.Fatalf("missing rollback journal: %v %v", journals, err)
	}
	content, err := os.ReadFile(journals[0])
	if err != nil || !strings.Contains(string(content), `"state":"prepared"`) || !strings.Contains(string(content), `"state":"applied"`) {
		t.Fatalf("journal data: %s %v", content, err)
	}
	backup, err := os.ReadFile(filepath.Join(filepath.Dir(journals[0]), "files", "d.txt"))
	if err != nil || string(backup) != "after\n" {
		t.Fatalf("preimage: %q %v", backup, err)
	}
}
