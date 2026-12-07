package bench

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/cost"
)

func TestHookAuditCountsRelativeExecInNativeTrial(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux exec tracing")
	}
	tracer, err := exec.LookPath("strace")
	if err != nil {
		t.Skip("strace unavailable")
	}
	if err := exec.Command(tracer, "-f", "-e", "trace=execve", "-o", os.DevNull, "--", "/bin/true").Run(); err != nil {
		t.Skip("kernel cannot trace child processes")
	}
	work := t.TempDir()
	otherPath := t.TempDir()
	if err := os.WriteFile(filepath.Join(otherPath, "codex"), []byte("#!/bin/sh\nexit 3\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", work+":"+os.Getenv("PATH"))
	hook := filepath.Join(work, "samcheonpo-hook")
	agent := filepath.Join(work, "codex")
	for path, body := range map[string]string{
		hook: "#!/bin/sh\nexit 0\n",
		agent: `#!/bin/sh
case "$RUN_TRIAL" in
    incomplete) exit 2 ;;
    timeout) exec sleep 60 ;;
    hook) ( cd "$HOOK_DIR" && ./samcheonpo-hook ) ;;
esac
printf '{"session_id":"synthetic"}\n'
`,
	} {
		if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	task := LiveTask{Name: "synthetic", Dir: t.TempDir(), Check: "true"}
	repo := filepath.Join(task.Dir, "repo")
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "input"), []byte("benchmark task\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := ABConfig{TimeoutSec: 15, HookAuditPaths: []string{hook}}
	if err := cfg.PrepareHookAudit(t.Context(), work); err != nil {
		t.Fatal(err)
	}
	prices, err := cost.Load("")
	if err != nil {
		t.Fatal(err)
	}
	claudeDir := t.TempDir()
	for _, tc := range []struct {
		name, evidence string
		count          int
	}{
		{"none", "verified_absent", 0},
		{"hook", "exec_observed", 1},
		{"incomplete", "unverified", -1},
		{"timeout", "unverified", -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			arm := Arm{Agent: "codex", Monitor: "none", NativeNoHooks: true,
				Cmd: []string{"codex", "exec"}, Env: map[string]string{"RUN_TRIAL": tc.name, "HOOK_DIR": work, "CODEX_HOME": t.TempDir(), "PATH": otherPath + ":" + os.Getenv("PATH")}}
			trialConfig := cfg
			if tc.name == "timeout" {
				trialConfig.TimeoutSec = 1
			}
			row := RunTrial(task, "native", arm, 0, trialConfig, prices, claudeDir, work)
			if row.HookAudit == nil || row.NativeHookEvidence != tc.evidence {
				t.Fatalf("audit evidence: %+v (%+v)", row, row.HookAudit)
			}
			if tc.count < 0 {
				if row.HookAudit.ExecCalls != nil || row.HookAudit.Problem == "" {
					t.Fatalf("incomplete run: %+v", row.HookAudit)
				}
			} else if row.HookAudit.ExecCalls == nil || *row.HookAudit.ExecCalls != tc.count {
				t.Fatalf("exec count: %+v, expected %d", row.HookAudit, tc.count)
			}
			if (row.MonitorKRW != nil) != (tc.name == "none") {
				t.Fatalf("unconfirmed absence affected cost: %+v", row)
			}
			if row.TimedOut != (tc.name == "timeout") {
				t.Fatalf("incorrect timeout evidence: %+v", row)
			}
			if err := ValidateRows([]TrialResult{row}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestHookAuditRejectsOpaqueExec(t *testing.T) {
	a := hookAuditor{}
	evidence := a.countExecs(strings.NewReader("12 execveat(8, \"\", [...], 0x0, AT_EMPTY_PATH) = 0\n"))
	if !evidence.incomplete {
		t.Fatal("an exec without a path became negative evidence")
	}
}
