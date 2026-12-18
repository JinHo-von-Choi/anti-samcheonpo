package live

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/contract"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/hookclient"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/ledger"
)

// The messages a session delivers switch with the language the user writes in.
func TestMessagesFollowTheUsersLanguage(t *testing.T) {
	t.Setenv("SAMCHEONPO_LANGUAGE", "")
	h := startDaemon(t)
	hangul := regexp.MustCompile(`[가-힣]`)
	failRuns := func(prefix string) string {
		var all strings.Builder
		for i := 0; i < 5; i++ {
			out := h.shell(fmt.Sprintf("%s%d", prefix, i), "python3 -m pytest tests/test_a.py", "FAILED tests/test_a.py::test_x - AssertionError", 1)
			b, _ := json.Marshal(out)
			all.Write(b)
		}
		return all.String()
	}
	h.send("UserPromptSubmit", map[string]any{"prompt": "Please fix the failing test in src"})
	english := failRuns("e")
	if !strings.Contains(english, "[samcheonpo] Observed") || hangul.MatchString(english) {
		t.Fatalf("English request got: %s", english)
	}
	h.send("UserPromptSubmit", map[string]any{"prompt": "다른 방법으로 실패하는 시험을 고쳐 줘"})
	korean := failRuns("k")
	if !strings.Contains(korean, "[삼천포] 관찰") {
		t.Fatalf("Korean request got: %s", korean)
	}
}

func writeTestShellGate(t *testing.T, root, name string) {
	t.Helper()
	dir := filepath.Join(root, "scripts")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nexit 0\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

// Each request allows one whole-suite run, even inside a compound command.
func TestFullSuiteBudgetIsEnforcedBeforeTheRun(t *testing.T) {
	h := startDaemon(t)
	writeTestShellGate(t, h.proj, "check-conformance.sh")
	yml := filepath.Join(h.proj, ".samcheonpo.yml")
	b, err := os.ReadFile(yml)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(yml, []byte(strings.Replace(string(b), "full_checks_per_request: 0", "full_checks_per_request: 1, full_check_commands: [check-conformance]", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	denied := func(out map[string]any) bool {
		hs, ok := out["hookSpecificOutput"].(map[string]any)
		return ok && hs["permissionDecision"] == "deny"
	}
	h.send("UserPromptSubmit", map[string]any{"prompt": "버튼 문구 고쳐 줘"})
	if out := h.shell("a", "go test ./...", "ok", 0); denied(out) {
		t.Fatalf("the first whole run is allowed: %v", out)
	}
	if out := h.shell("b", "(echo start; go test -race ./... 2>&1 | tail -5) > /tmp/out.txt", "ok", 0); !denied(out) {
		t.Fatalf("a second whole run in a compound command is refused: %v", out)
	}
	if out := h.shell("c", "go test ./internal/live", "ok", 0); denied(out) {
		t.Fatalf("a selected run stays allowed: %v", out)
	}
	h.send("UserPromptSubmit", map[string]any{"prompt": "전체 시험 돌려"})
	if out := h.shell("d", "go test ./...", "ok", 0); denied(out) {
		t.Fatalf("the user asked for it: %v", out)
	}
	h.send("UserPromptSubmit", map[string]any{"prompt": "문구만 고쳐 줘"})
	if out := h.shell("e", "sh scripts/check-conformance.sh", "ok", 0); denied(out) {
		t.Fatalf("the first gate run of a request is allowed: %v", out)
	}
	if out := h.shell("f", "sh scripts/check-conformance.sh", "ok", 0); !denied(out) {
		t.Fatalf("a project gate named in the settings counts: %v", out)
	}
	// the host refused a whole run after the hook let it through: it never
	// returned a result, so it used none of the allowance
	h.send("UserPromptSubmit", map[string]any{"prompt": "문구 하나 더 고쳐 줘"})
	h.send("PreToolUse", map[string]any{"tool_name": "Bash", "tool_use_id": "g", "tool_input": map[string]any{"command": "cat > a.txt <<'EOF'\nx\nEOF\ngo test ./..."}})
	time.Sleep(5 * time.Millisecond)
	h.shell("h", "ls", "a.txt", 0)
	time.Sleep(5 * time.Millisecond)
	h.shell("i", "ls", "a.txt", 0)
	if out := h.shell("j", "go test ./...", "ok", 0); denied(out) {
		t.Fatalf("a refused run that returned nothing does not use the allowance: %v", out)
	}
}

func TestAcceptedSuiteWireAllowsChangedInputsOnce(t *testing.T) {
	h := startDaemon(t)
	yml := filepath.Join(h.proj, ".samcheonpo.yml")
	config, err := os.ReadFile(yml)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(yml, []byte(strings.Replace(string(config), "full_checks_per_request: 0", "full_checks_per_request: 1", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(contract.Dir(h.proj), 0700); err != nil {
		t.Fatal(err)
	}
	raw := "goal: src/a.py의 값을 바꾼다\ndone:\n  - id: all\n    check: go test ./...\n    pure: true\n"
	if err = os.WriteFile(contract.Path(h.proj), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	h.send("UserPromptSubmit", map[string]any{"prompt": "계약대로 src/a.py를 수정해 줘"})
	if out, stderr, ok := hookclient.Query("Command", CommandInput{Name: "accept", Root: h.proj, Session: "sess-1"}, 5*time.Second); !ok || stderr != "" {
		t.Fatalf("accept: %q %q", out, stderr)
	}
	denied := func(out map[string]any) bool {
		hs, _ := out["hookSpecificOutput"].(map[string]any)
		return hs["permissionDecision"] == "deny"
	}
	if out := h.shell("before", "go test ./...", "ok", 0); denied(out) {
		t.Fatalf("first suite: %v", out)
	}
	generation := h.workspaceGeneration()
	path := filepath.Join(h.proj, "src", "a.py")
	edit := map[string]any{"tool_name": "Write", "tool_use_id": "change",
		"tool_input": map[string]any{"file_path": path, "content": "x = 2\n"}}
	if out := h.send("PreToolUse", edit); denied(out) {
		t.Fatalf("source edit: %v", out)
	}
	if err := os.WriteFile(path, []byte("x = 2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	edit["tool_response"] = map[string]any{"type": "update"}
	h.send("PostToolUse", edit)
	h.settleWorkspace(generation)
	db, err := ledger.OpenReadOnly(h.db)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// The watcher can settle before the event worker applies a write.
	var editObserved bool
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		err = db.QueryRow(`SELECT EXISTS(SELECT 1 FROM event WHERE session_id='sess-1' AND raw_tool='Write' AND category='produce')`).Scan(&editObserved)
		if err != nil {
			t.Fatal(err)
		}
		if editObserved {
			break
		}
	}
	if !editObserved {
		t.Fatal("source edit did not reach the event worker")
	}
	if out := h.shell("after", "go test ./...", "ok", 0); denied(out) {
		events, err := db.EventsOf("sess-1")
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range events {
			t.Logf("event %d %s: paths=%v before=%q after=%q execution=%q", ev.Seq, ev.Summary, ev.Paths, ev.WSBefore, ev.WSAfter, ev.ExecFP)
		}
		t.Fatalf("required check after edit: %v", out)
	}
	if out := h.shell("duplicate", "go test ./...", "ok", 0); !denied(out) {
		t.Fatalf("repeat on unchanged input: %v", out)
	}
}
