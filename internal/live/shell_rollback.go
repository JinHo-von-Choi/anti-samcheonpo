package live

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/fp"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/procgroup"
)

const (
	shellCandidateBytes  = 64 << 10
	shellCandidateFiles  = 8
	shellCandidateBudget = 750 * time.Microsecond
)

func shellResultKnown(ev *event.Event) bool {
	return !ev.Background && ev.ExitCode != nil && *ev.ExitCode >= 0
}

func shellCandidateState(root *os.Root, rel string, buffer []byte) (string, error) {
	path := filepath.FromSlash(rel)
	fi, err := root.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "absent", nil
	}
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() || fi.Size() > shellCandidateBytes {
		return "", errors.New("file is not a small regular file")
	}
	f, err := procgroup.OpenFileForInspection(root, path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(fi, opened) || !opened.Mode().IsRegular() ||
		procgroup.HardLinked(filepath.Join(root.Name(), path), opened) {
		return "", errors.New("path changed during observation")
	}
	h := sha256.New()
	n, err := io.CopyBuffer(h, io.LimitReader(f, shellCandidateBytes+1), buffer)
	if err != nil || n > shellCandidateBytes {
		return "", errors.New("file could not be observed within the limit")
	}
	return hex.EncodeToString(h.Sum(nil)) + ":" + opened.Mode().String(), nil
}

// snapshotShellCandidates records only bounded paths named by the command.
// The comparison is evidence of a change, never of authorship.
func (s *Session) snapshotShellCandidates(ev *event.Event, deadline time.Time) {
	if ev.Tool != event.ToolShell || len(ev.ShellWrites) == 0 && len(ev.ShellPatches) == 0 && !ev.Mutating && !ev.Unknown {
		return
	}
	if ev.Dir != "" || len(ev.ShellWrites) == 0 ||
		len(ev.ShellWrites) > shellCandidateFiles || len(ev.ShellPatches) > 0 {
		ev.ShellChangeReason = "shell_write_targets_unverified"
		return
	}
	until := time.Now().Add(shellCandidateBudget)
	if margin := deadline.Add(-preMargin); !deadline.IsZero() && margin.Before(until) {
		until = margin
	}
	if id, certain := fp.ExecFP(ev.Cmd, ""); !certain || id != ev.ExecFP {
		ev.ShellChangeReason = "shell_write_targets_unverified"
		return
	}
	if time.Now().After(until) {
		ev.ShellChangeReason = "shell_write_snapshot_budget"
		return
	}
	root, err := os.OpenRoot(s.Root)
	if err != nil {
		ev.ShellChangeReason = "shell_write_snapshot_missing"
		return
	}
	defer root.Close()
	ev.ShellBefore = make(map[string]string, len(ev.ShellWrites))
	buffer := make([]byte, 16<<10)
	for _, p := range ev.ShellWrites {
		if time.Now().After(until) {
			ev.ShellChangeReason = "shell_write_snapshot_budget"
			break
		}
		if strings.ContainsAny(p, "*?[]{}") {
			ev.ShellChangeReason = "shell_write_targets_unverified"
			continue
		}
		rel := s.rollbackRel(p)
		if rel == "" {
			ev.ShellChangeReason = "shell_write_snapshot_missing"
			continue
		}
		hash, err := shellCandidateState(root, rel, buffer)
		if err != nil {
			ev.ShellChangeReason = "shell_write_snapshot_missing"
			continue
		}
		ev.ShellBefore[rel] = hash
	}
}

// shellCandidateChanges does the post-call reads on the observation worker.
func (s *Session) shellCandidateChanges(before map[string]string, reason string, resultKnown bool) ([]string, string) {
	if len(before) == 0 {
		return nil, reason
	}
	if !resultKnown {
		return nil, "shell_write_result_unverified"
	}
	root, err := os.OpenRoot(s.Root)
	if err != nil {
		return nil, "shell_write_snapshot_missing"
	}
	defer root.Close()
	var candidates []string
	buffer := make([]byte, 16<<10)
	for path, old := range before {
		now, err := shellCandidateState(root, path, buffer)
		if err != nil {
			reason = "shell_write_snapshot_missing"
			continue
		}
		if now != old {
			candidates = append(candidates, path)
		}
	}
	slices.Sort(candidates)
	return candidates, reason
}
