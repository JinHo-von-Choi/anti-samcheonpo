package bench

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

const hookAuditMethod = "linux-strace-exec-count/1"

// HookAuditObservation contains only a scoped count. Nil ExecCalls means
// incomplete coverage, including a failed witness or interrupted trial.
type HookAuditObservation struct {
	Method        string `json:"method"`
	ProfileSHA256 string `json:"profile_sha256"`
	ExecCalls     *int   `json:"exec_calls,omitempty"`
	Problem       string `json:"problem,omitempty"`
}

type hookAuditor struct {
	tracer, profile, witness string
	names                    map[string]bool
}

// PrepareHookAudit checks the configured launch paths before any paid trials.
// It also creates an independent child-exec witness for each trial.
func (c *ABConfig) PrepareHookAudit(ctx context.Context, work string) error {
	c.hookAudit = nil
	if len(c.HookAuditPaths) == 0 {
		return nil
	}
	if runtime.GOOS != "linux" {
		return errors.New("hook_audit_paths requires a Linux benchmark runner")
	}
	if len(c.HookAuditPaths) > 16 {
		return errors.New("hook_audit_paths accepts at most 16 launch paths")
	}
	tracer, err := exec.LookPath("strace")
	if err != nil {
		return errors.New("hook_audit_paths requires strace")
	}
	tracerBinary, err := os.Open(tracer)
	if err != nil {
		return fmt.Errorf("identify hook auditor: %w", err)
	}
	hash := sha256.New()
	_, hashErr := io.Copy(hash, tracerBinary)
	if err := errors.Join(hashErr, tracerBinary.Close()); err != nil {
		return fmt.Errorf("identify hook auditor: %w", err)
	}
	tracerHash := hex.EncodeToString(hash.Sum(nil))
	paths := make([]string, 0, len(c.HookAuditPaths))
	names := map[string]bool{}
	for _, p := range c.HookAuditPaths {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return errors.New("hook audit launch paths must be absolute and clean")
		}
		if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0 {
			return errors.New("hook audit launch paths must name executable files")
		}
		real, err := filepath.EvalSymlinks(p)
		if err != nil {
			return errors.New("cannot resolve hook audit launch path")
		}
		names[filepath.Base(p)] = true
		names[filepath.Base(real)] = true
		paths = append(paths, p)
	}
	slices.Sort(paths)
	paths = slices.Compact(paths)
	witness, err := os.CreateTemp(work, ".hook-audit-witness-")
	if err != nil {
		return err
	}
	defer func() {
		if c.hookAudit == nil {
			_ = os.Remove(witness.Name())
		}
	}()
	_, writeErr := witness.WriteString("#!/bin/sh\nexit 0\n")
	if err := errors.Join(writeErr, witness.Chmod(0o700), witness.Close()); err != nil {
		return err
	}
	witnessPath, err := filepath.Abs(witness.Name())
	if err != nil {
		return err
	}
	aliases := make([]string, 0, len(names))
	for name := range names {
		aliases = append(aliases, name)
	}
	slices.Sort(aliases)
	identity := append([]string{hookAuditMethod, runtime.GOARCH, tracerHash}, paths...)
	digest := sha256.Sum256([]byte(strings.Join(append(identity, aliases...), "\x00")))
	a := &hookAuditor{tracer: tracer, profile: hex.EncodeToString(digest[:]), witness: witnessPath, names: names}
	for _, path := range paths {
		probe, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, _, evidence := a.run(probe, work, []string{"SAMCHEONPO_NO_SPAWN=1"}, []string{path, "--version"})
		cancel()
		if evidence.ExecCalls == nil || *evidence.ExecCalls == 0 {
			return fmt.Errorf("hook audit positive control failed for %s (%s)", filepath.Base(path), evidence.Problem)
		}
	}
	c.hookAudit = a
	return nil
}

func (a *hookAuditor) run(ctx context.Context, dir string, env, argv []string) ([]byte, error, HookAuditObservation) {
	r := HookAuditObservation{Method: hookAuditMethod, ProfileSHA256: a.profile}
	if filepath.Base(argv[0]) == argv[0] {
		// Match exec.Command in untraced trials: resolve the executable in
		// the runner's PATH, before the trial's environment takes effect.
		executable, err := exec.LookPath(argv[0])
		if err != nil {
			r.Problem = "agent_executable_unavailable"
			return nil, err, r
		}
		argv = append([]string{executable}, argv[1:]...)
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		r.Problem = "exec_trace_pipe_unavailable"
		return nil, err, r
	}
	defer reader.Close()
	stream := make(chan execCounts, 1)
	go func() { stream <- a.countExecs(reader) }()
	// The tracer writes into an anonymous pipe owned by the runner. No
	// exec paths or trace lines are written to a result or diagnostic file.
	output := fmt.Sprintf("/proc/%d/fd/%d", os.Getpid(), writer.Fd())
	args := []string{"-f", "-qq", "-s", "0", "-xx",
		"-e", "trace=execve,execveat", "-e", "signal=none", "-o", output, "--",
		"/bin/sh", "-c", `"$1" && shift && exec "$@"`, "hook-audit", a.witness}
	out, runErr := run(ctx, dir, env, a.tracer, append(args, argv...)...)
	_ = reader.SetReadDeadline(time.Now().Add(time.Second))
	_ = writer.Close()
	counts := <-stream
	switch {
	case runErr != nil:
		r.Problem = "traced_run_incomplete"
	case bytes.HasPrefix(out, []byte("strace:")) || bytes.Contains(out, []byte("\nstrace:")):
		r.Problem = "tracer_diagnostic"
	case counts.incomplete || counts.witnesses != 1:
		r.Problem = "missing_or_incomplete_exec_trace"
	default:
		r.ExecCalls = &counts.hooks
	}
	return out, runErr, r
}

type execCounts struct {
	hooks, witnesses int
	incomplete       bool
}

func (a *hookAuditor) countExecs(src io.Reader) execCounts {
	var counts execCounts
	sc := bufio.NewScanner(src)
	sc.Buffer(make([]byte, 16<<10), 64<<10)
	for sc.Scan() {
		_, line, ok := strings.Cut(sc.Text(), " ")
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "<... execve resumed>") || strings.HasPrefix(line, "<... execveat resumed>") {
			continue
		}
		if !ok || (!strings.HasPrefix(line, "execve(") && !strings.HasPrefix(line, "execveat(")) {
			counts.incomplete = true
			continue
		}
		first := strings.IndexByte(line, '"')
		last := strings.LastIndexByte(line, '"') // -s 0 omits the other argument strings
		if first < 0 || first == last {
			counts.incomplete = true
			continue
		}
		path, err := strconv.Unquote(line[first : last+1])
		if err != nil || path == "" || strings.Contains(path, "/fd/") {
			counts.incomplete = true
			continue
		}
		switch {
		case path == a.witness:
			counts.witnesses++
		case a.names[filepath.Base(path)]:
			counts.hooks++
		}
	}
	if sc.Err() != nil {
		counts.incomplete = true
		_, _ = io.Copy(io.Discard, src) // let a live tracer drain and close
	}
	return counts
}

func (r TrialResult) nativeHookAbsenceConfirmed() bool {
	return r.NativeHookDisableRequested && r.NativeHookEvidence == "verified_absent" &&
		r.NativeLedgerAbsent != nil && *r.NativeLedgerAbsent && r.HookAudit != nil &&
		r.HookAudit.Method == hookAuditMethod && r.HookAudit.ProfileSHA256 != "" &&
		r.HookAudit.ExecCalls != nil && *r.HookAudit.ExecCalls == 0 && r.HookAudit.Problem == ""
}
