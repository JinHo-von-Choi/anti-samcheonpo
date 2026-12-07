package live

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/config"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/fp"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/lang"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/procgroup"
)

// Files larger than this, or beyond the session total, are not kept: the
// rollback reports them as untracked instead of restoring a partial copy.
const (
	maxTrackedFile  = 1 << 20
	maxTrackedTotal = 64 << 20
)

// fileState is a file's content at one point; absent means it did not exist.
type fileState struct {
	data   []byte
	absent bool
	mode   os.FileMode
}

func (f fileState) hash() string {
	if f.absent {
		return ""
	}
	h := sha256.Sum256(f.data)
	return hex.EncodeToString(h[:])
}

func (f fileState) fingerprint() string {
	if f.absent {
		return "absent"
	}
	return fp.Hash(f.hash(), f.mode.String())
}

// rollbackState keeps what is needed to undo the agent's file writes back to
// the last confirmed progress. It covers regular files changed through write
// and edit tools whose result could be reproduced from the tool input; shell
// commands, links, special files and anything whose ownership is unclear are
// listed as not covered and never written.
type rollbackState struct {
	baseline    map[string]fileState // before the agent's first write
	snapshot    map[string]fileState // at the last confirmed progress
	snapshotSeq int64
	agentHash   map[string]string            // what the agent's last write left
	agentSeq    map[string]int64             // last verified dedicated write
	shellSeq    map[string]int64             // last observed shell change
	untracked   map[string]string            // path -> why it cannot be restored
	expect      map[string]map[string]string // call -> path -> hash the tool input implies
	bytes       int64
}

func (r *rollbackState) init() {
	if r.baseline == nil {
		r.baseline, r.snapshot, r.agentHash, r.untracked = map[string]fileState{}, map[string]fileState{}, map[string]string{}, map[string]string{}
		r.expect = map[string]map[string]string{}
		r.agentSeq, r.shellSeq = map[string]int64{}, map[string]int64{}
		r.snapshotSeq = -1
	}
}

// rollbackRel returns the project-relative slash path of p, or "" when p is
// outside the project.
func (s *Session) rollbackRel(p string) string {
	if p == "" {
		return ""
	}
	abs := p
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(s.Root, p)
	}
	rel, err := filepath.Rel(s.Root, abs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	return filepath.ToSlash(rel)
}

// readState reads a project file through a root-confined handle. Links,
// hard-linked files and special files are refused: restoring them could
// change something outside the path the agent named.
func readState(root *os.Root, rel string) (fileState, error) {
	name := filepath.FromSlash(rel)
	st, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return fileState{absent: true}, nil
	}
	if err != nil {
		return fileState{}, err
	}
	switch {
	case st.Mode()&fs.ModeSymlink != 0:
		return fileState{}, fmt.Errorf("%s", lang.T("심볼릭 링크라 다루지 않음"))
	case !st.Mode().IsRegular():
		return fileState{}, fmt.Errorf("%s", lang.T("일반 파일이 아님"))
	case st.Size() > maxTrackedFile:
		return fileState{}, fmt.Errorf(lang.T("파일이 %dMB보다 큼"), maxTrackedFile>>20)
	}
	if procgroup.HardLinked(filepath.Join(root.Name(), name), st) {
		return fileState{}, fmt.Errorf("%s", lang.T("하드링크라 다른 위치도 바뀔 수 있어 다루지 않음"))
	}
	f, err := procgroup.OpenFileForInspection(root, name)
	if err != nil {
		return fileState{}, err
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil {
		return fileState{}, err
	}
	if !os.SameFile(st, actual) || !actual.Mode().IsRegular() ||
		procgroup.HardLinked(filepath.Join(root.Name(), name), actual) {
		return fileState{}, errors.New(lang.T("파일을 확인하는 동안 경로가 바뀜"))
	}
	b, err := io.ReadAll(io.LimitReader(f, maxTrackedFile+1))
	if err != nil {
		return fileState{}, err
	}
	if len(b) > maxTrackedFile {
		return fileState{}, fmt.Errorf(lang.T("파일이 %dMB보다 큼"), maxTrackedFile>>20)
	}
	return fileState{data: b, mode: actual.Mode().Perm()}, nil
}

// keep stores a state within the session budget; called with s.mu held.
func (s *Session) keep(m map[string]fileState, rel string, f fileState) bool {
	r := &s.rb
	if old, ok := m[rel]; ok {
		r.bytes -= int64(len(old.data))
	}
	if r.bytes+int64(len(f.data)) > maxTrackedTotal {
		r.untracked[rel] = lang.T("보관 용량 초과")
		delete(m, rel)
		return false
	}
	m[rel] = f
	r.bytes += int64(len(f.data))
	return true
}

// expectedContent is the full content a Write, Edit or MultiEdit leaves in a
// file whose current state is cur. ok is false for anything it cannot
// reproduce exactly, so ownership is never guessed.
func expectedContent(tool string, input json.RawMessage, cur fileState) (string, bool) {
	type edit struct {
		OldString  string `json:"old_string"`
		NewString  string `json:"new_string"`
		ReplaceAll bool   `json:"replace_all"`
	}
	var p struct {
		Content    string `json:"content"`
		OldString  string `json:"old_string"`
		NewString  string `json:"new_string"`
		ReplaceAll bool   `json:"replace_all"`
		Edits      []edit `json:"edits"`
	}
	if json.Unmarshal(input, &p) != nil {
		return "", false
	}
	if tool == "Write" {
		return p.Content, true
	}
	if cur.absent {
		return "", false
	}
	text := string(cur.data)
	edits := p.Edits
	switch tool {
	case "Edit":
		edits = []edit{{p.OldString, p.NewString, p.ReplaceAll}}
	case "MultiEdit":
	default:
		return "", false
	}
	for _, e := range edits {
		if e.OldString == "" || !strings.Contains(text, e.OldString) {
			return "", false
		}
		if e.ReplaceAll {
			text = strings.ReplaceAll(text, e.OldString, e.NewString)
		} else {
			text = strings.Replace(text, e.OldString, e.NewString, 1)
		}
	}
	return text, true
}

func hashText(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// trackBefore runs before a write tool call, with s.mu held. It records the
// content before the agent's first write to a file, marks a file whose
// content changed since the agent's last write (someone else edited it), and
// remembers what the tool input says the file will contain.
func (s *Session) trackBefore(in HookInput, call string, paths []string) {
	s.rb.init()
	root, err := os.OpenRoot(s.Root)
	if err != nil {
		return
	}
	defer root.Close()
	for _, p := range paths {
		rel := s.rollbackRel(p)
		if rel == "" {
			continue
		}
		if _, ok := s.rb.untracked[rel]; ok {
			continue
		}
		cur, err := readState(root, rel)
		if err != nil {
			s.rb.untracked[rel] = err.Error()
			continue
		}
		if _, ok := s.rb.baseline[rel]; !ok {
			if !s.keep(s.rb.baseline, rel, cur) {
				continue
			}
		} else if h, ok := s.rb.agentHash[rel]; ok && h != cur.fingerprint() {
			s.rb.untracked[rel] = lang.T("AI가 쓴 뒤 다른 편집이 섞여 소유권을 확정할 수 없음")
			continue
		}
		if text, ok := expectedContent(in.ToolName, in.ToolInput, cur); ok {
			if s.rb.expect[call] == nil {
				s.rb.expect[call] = map[string]string{}
			}
			s.rb.expect[call][rel] = hashText(text)
		}
	}
}

// trackAfter runs after a successful write tool call, with s.mu held. The
// result counts as the agent's only when it equals what the tool input
// implied; otherwise the file's ownership is unknown and it is not restored.
func (s *Session) trackAfter(call string, paths []string, seq int64) {
	s.rb.init()
	expect := s.rb.expect[call]
	delete(s.rb.expect, call)
	root, err := os.OpenRoot(s.Root)
	if err != nil {
		return
	}
	defer root.Close()
	for _, p := range paths {
		rel := s.rollbackRel(p)
		if rel == "" {
			continue
		}
		if _, ok := s.rb.baseline[rel]; !ok {
			continue
		}
		cur, err := readState(root, rel)
		if err != nil {
			s.rb.untracked[rel] = err.Error()
			continue
		}
		s.rb.agentHash[rel] = cur.fingerprint()
		if _, ok := s.rb.untracked[rel]; ok {
			continue
		}
		want, ok := expect[rel]
		switch {
		case !ok:
			s.rb.untracked[rel] = lang.T("도구 입력으로 결과를 재현할 수 없어 소유권을 확정할 수 없음")
		case want != cur.hash():
			s.rb.untracked[rel] = lang.T("도구 결과와 실제 파일이 달라 소유권을 확정할 수 없음(동시 편집 가능)")
		default:
			s.rb.agentSeq[rel] = max(s.rb.agentSeq[rel], seq)
		}
	}
}

func (s *Session) noteShellChanges(ev *event.Event) {
	if len(ev.ShellChangeCandidates) == 0 {
		return
	}
	s.rb.init()
	for _, path := range ev.ShellChangeCandidates {
		s.rb.shellSeq[path] = max(s.rb.shellSeq[path], ev.Seq)
	}
}

// snapshotProgress keeps the agent-touched files as they are at a progress
// point a passing check confirmed (estimated progress from writes alone is
// not a safe point to return to). Called with s.mu held.
func (s *Session) snapshotProgress(seq int64, reason string) {
	if s.isolated {
		return
	}
	s.rb.init()
	root, err := os.OpenRoot(s.Root)
	if err != nil {
		return
	}
	defer root.Close()
	for rel := range s.rb.agentHash {
		if s.rb.shellSeq[rel] > s.rb.agentSeq[rel] {
			continue
		}
		f, err := readState(root, rel)
		if err != nil {
			s.rb.untracked[rel] = err.Error()
			continue
		}
		s.keep(s.rb.snapshot, rel, f)
	}
	s.rb.snapshotSeq = seq
	s.goldenCapture(seq, reason)
}

type rollbackItem struct {
	Path    string `json:"path"`
	Action  string `json:"action"` // restore | delete
	Reason  string `json:"reason,omitempty"`
	current string
	target  fileState
}

// targetFn names the content a path returns to; ok is false with the reason
// when the plan has nothing to return it to.
type targetFn func(rel string) (target fileState, ok bool, reason string)

// rollbackPlan lists what a rollback to the last confirmed progress would do
// and its plan ID. Called with s.mu held.
func (s *Session) rollbackPlan() (todo, skipped []rollbackItem, id string) {
	s.rb.init()
	seen := map[string]bool{}
	var paths []string
	for rel := range s.rb.agentHash {
		seen[rel] = true
		paths = append(paths, rel)
	}
	for rel := range s.rb.untracked {
		if !seen[rel] {
			paths = append(paths, rel)
		}
	}
	target := func(rel string) (fileState, bool, string) {
		if t, ok := s.rb.snapshot[rel]; ok {
			return t, true, ""
		}
		if t, ok := s.rb.baseline[rel]; ok {
			return t, true, ""
		}
		return fileState{}, false, lang.T("되돌릴 기준 내용이 없음")
	}
	return s.planWith(paths, target, "rollback-plan", fmt.Sprint(s.rb.snapshotSeq))
}

// planWith builds a plan over paths: a file is restored only when it still
// holds what the agent last wrote, so a person's later edit is never
// overwritten. Called with s.mu held.
func (s *Session) planWith(paths []string, target targetFn, salt ...string) (todo, skipped []rollbackItem, id string) {
	sort.Strings(paths)
	root, err := os.OpenRoot(s.Root)
	if err != nil {
		for _, rel := range paths {
			skipped = append(skipped, rollbackItem{Path: rel, Reason: lang.T("프로젝트 폴더를 열 수 없음")})
		}
		return nil, skipped, ""
	}
	defer root.Close()
	var parts []string
	for _, rel := range paths {
		if why, ok := s.rb.untracked[rel]; ok {
			skipped = append(skipped, rollbackItem{Path: rel, Reason: why})
			continue
		}
		if s.rb.shellSeq[rel] > s.rb.agentSeq[rel] {
			skipped = append(skipped, rollbackItem{Path: rel, Reason: s.pick("마지막 편집 뒤 셸 변경이 관측되어 소유권 미확인", "shell change after the last verified edit left ownership uncertain")})
			continue
		}
		target, ok, why := target(rel)
		if !ok {
			skipped = append(skipped, rollbackItem{Path: rel, Reason: why})
			continue
		}
		cur, err := readState(root, rel)
		if err != nil {
			skipped = append(skipped, rollbackItem{Path: rel, Reason: err.Error()})
			continue
		}
		if cur.hash() == target.hash() && cur.absent == target.absent {
			continue
		}
		current := cur.fingerprint()
		if current != s.rb.agentHash[rel] {
			skipped = append(skipped, rollbackItem{Path: rel, Reason: lang.T("AI가 마지막으로 쓴 뒤 다른 곳에서 바뀌어 덮어쓰지 않음")})
			continue
		}
		action := "restore"
		if target.absent {
			action = "delete"
		}
		todo = append(todo, rollbackItem{Path: rel, Action: action, current: current, target: target})
		parts = append(parts, rel, action, current, target.fingerprint())
	}
	if len(todo) > 0 {
		id = fp.Hash(append(salt, parts...)...)[:8]
	}
	return todo, skipped, id
}

func (s *Session) rollbackBasis() string {
	if s.rb.snapshotSeq >= 0 {
		return fmt.Sprintf(lang.T("마지막으로 진척이 확인된 시점(이벤트 %d)"), s.rb.snapshotSeq)
	}
	return lang.T("AI가 이 세션에서 처음 쓰기 전 상태(아직 확인된 진척 없음)")
}

// rollback previews (arg "") or applies (arg "apply <plan ID>") a rollback to
// the last confirmed progress. "golden ..." addresses a recorded passing
// point instead. Applying needs the ID of a preview that is still valid, so
// what the user saw is exactly what is written. Called without s.mu.
func (s *Session) rollback(arg string) (string, error) {
	fields := strings.Fields(arg)
	if len(fields) > 0 && fields[0] == "golden" {
		return s.goldenRollback(fields[1:])
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	todo, skipped, id := s.rollbackPlan()
	apply, applyID := false, ""
	if len(fields) > 0 && fields[0] == "apply" {
		apply = true
		if len(fields) > 1 {
			applyID = fields[1]
		}
	}
	return s.runRollback(todo, skipped, id, s.rollbackBasis(), "rollback", apply, applyID, s.rb.snapshotSeq)
}

// runRollback renders a plan and, when apply names its ID, writes it. Called
// with s.mu held.
func (s *Session) runRollback(todo, skipped []rollbackItem, id, basis, command string, apply bool, applyID string, basisSeq int64) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, lang.T("되돌리기 기준: %s\n"), basis)
	if len(todo) == 0 {
		b.WriteString(lang.T("되돌릴 파일이 없다.\n"))
	}
	for _, it := range todo {
		verb := lang.T("이전 내용으로 복구")
		if it.Action == "delete" {
			verb = lang.T("AI가 새로 만든 파일이라 삭제")
		}
		fmt.Fprintf(&b, "- %s: %s\n", it.Path, verb)
	}
	for _, it := range skipped {
		fmt.Fprintf(&b, lang.T("- %s: 대상 아님 (%s)\n"), it.Path, it.Reason)
	}
	b.WriteString(lang.T("셸 명령으로 바뀐 파일은 대상이 아니다.\n"))
	candidates := map[string]bool{}
	if s.eng != nil {
		for _, ev := range s.eng.St.Events {
			if ev.Seq <= basisSeq {
				continue
			}
			for _, path := range ev.ShellChangeCandidates {
				if s.rb.shellSeq[path] > s.rb.agentSeq[path] {
					candidates[path] = true
				}
			}
		}
	}
	for _, path := range slices.Sorted(maps.Keys(candidates)) {
		fmt.Fprintf(&b, s.pick("- %s: 셸 변경 관측, 소유권 미확인\n", "- %s: shell change observed, owner unverified\n"), path)
	}
	if !apply || len(todo) == 0 {
		if len(todo) > 0 {
			fmt.Fprintf(&b, lang.T("미리보기다. 이대로 되돌리려면 /samcheonpo:%s apply %s 를 실행한다.\n"), command, id)
		}
		return b.String(), nil
	}
	if applyID != id {
		b.WriteString(lang.T("적용하지 않았다: 계획 ID가 없거나 미리본 뒤 파일이 바뀌었다. 위 내용을 확인하고 표시된 ID로 다시 실행한다.\n"))
		fmt.Fprintf(&b, lang.T("현재 계획 ID: %s\n"), id)
		return b.String(), nil
	}
	root, err := os.OpenRoot(s.Root)
	if err != nil {
		return "", err
	}
	defer root.Close()
	backupParent := filepath.Join(config.Home(), "backup", "rollback", s.ID)
	if err := os.MkdirAll(backupParent, 0o700); err != nil {
		return b.String(), err
	}
	backup, err := os.MkdirTemp(backupParent, time.Now().UTC().Format("20060102T150405Z")+"-")
	if err != nil {
		return b.String(), err
	}
	journal, err := os.OpenFile(filepath.Join(backup, "journal.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return b.String(), err
	}
	defer journal.Close()
	save := json.NewEncoder(journal)
	recovery := filepath.Join(".samcheonpo", "rollback-recovery", filepath.Base(backup))
	if err := prepareRollbackRecovery(root, recovery); err != nil {
		return b.String(), err
	}
	record := func(it rollbackItem, before fileState, preserved, state string) error {
		entry := map[string]string{"path": it.Path, "action": it.Action, "state": state, "plan": id,
			"before": it.current, "after": it.target.fingerprint(),
			"before_mode": before.mode.String(), "after_mode": it.target.mode.String()}
		if preserved != "" {
			entry["recovery_path"] = filepath.ToSlash(preserved)
		}
		if err := save.Encode(entry); err != nil {
			return err
		}
		return journal.Sync()
	}
	var done []rollbackItem
	var failed []string
	for _, it := range todo {
		name := filepath.FromSlash(it.Path)
		preserved := ""
		cur, err := readState(root, it.Path)
		if err != nil || cur.fingerprint() != it.current {
			failed = append(failed, it.Path+lang.T(": 적용 직전에 내용이 바뀌어 건너뜀"))
			continue
		}
		if !cur.absent {
			dst := filepath.Join(backup, "files", filepath.FromSlash(it.Path))
			if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
				failed = append(failed, it.Path+lang.T(": 백업 실패: ")+err.Error())
				continue
			}
			if err := saveRollbackBackup(dst, cur.data); err != nil {
				failed = append(failed, it.Path+lang.T(": 백업 실패: ")+err.Error())
				continue
			}
			preserved = filepath.Join(recovery, name)
			if err := root.MkdirAll(filepath.Dir(preserved), 0o700); err != nil {
				failed = append(failed, it.Path+": "+err.Error())
				continue
			}
		}
		if err := record(it, cur, preserved, "prepared"); err != nil {
			failed = append(failed, it.Path+": "+err.Error())
			break
		}
		if preserved != "" {
			if err := checkRollbackPreimage(root, it.Path, it.current); err != nil {
				failed = append(failed, it.Path+": "+err.Error())
				continue
			}
			if err := root.Rename(name, preserved); err != nil {
				failed = append(failed, it.Path+": "+err.Error())
				continue
			}
			err = checkRollbackPreimage(root, filepath.ToSlash(preserved), it.current)
		}
		if err == nil && it.Action != "delete" {
			mode := it.target.mode
			if mode == 0 {
				mode = cur.mode
			}
			err = writeInRoot(root, it.Path, it.target.data, mode)
		}
		if err != nil {
			if preserved != "" {
				// If another writer has already used the path, preserve
				// both versions. A link never replaces that writer's file.
				if restoreErr := root.Link(preserved, name); restoreErr == nil {
					if cleanupErr := root.Remove(preserved); cleanupErr != nil {
						err = errors.Join(err, cleanupErr)
					}
				} else {
					err = fmt.Errorf("%w (original retained at %s: %v)", err, preserved, restoreErr)
				}
			}
			failed = append(failed, it.Path+": "+err.Error())
			continue
		}
		s.rb.agentHash[it.Path] = it.target.fingerprint()
		done = append(done, it)
		if err := record(it, cur, preserved, "applied"); err != nil {
			failed = append(failed, it.Path+": "+err.Error())
			break
		}
	}
	if s.ws != nil {
		s.ws.Invalidate()
	}
	if s.db != nil {
		restored, _ := json.Marshal(done)
		skip, _ := json.Marshal(skipped)
		_, err := s.db.Exec(`INSERT INTO rollback(session_id, at, basis_seq, restored, skipped, failed) VALUES (?,?,?,?,?,?)`,
			s.ID, time.Now().UTC().Format(time.RFC3339Nano), basisSeq, string(restored), string(skip), strings.Join(failed, "\n"))
		s.recordStorageError(err)
	}
	fmt.Fprintf(&b, lang.T("%d개 파일을 되돌렸다.\n"), len(done))
	if len(done) > 0 {
		fmt.Fprintf(&b, lang.T("바꾸기 전 내용은 %s 에 백업했다.\n"), backup)
	}
	for _, f := range failed {
		fmt.Fprintf(&b, lang.T("실패: %s\n"), f)
	}
	return b.String(), nil
}

// Check that this worktree can install or return a file without replacing an
// existing destination before displacing any originals.
func prepareRollbackRecovery(root *os.Root, dir string) error {
	if err := root.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return err
	}
	if err := root.Mkdir(dir, 0o700); err != nil {
		return err
	}
	probe := filepath.Join(dir, ".link-probe")
	f, err := root.OpenFile(probe, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return errors.Join(err, root.Remove(probe))
	}
	alias := probe + "-target"
	if err := root.Link(probe, alias); err != nil {
		return errors.Join(err, root.Remove(probe))
	}
	return errors.Join(root.Remove(alias), root.Remove(probe))
}

func saveRollbackBackup(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// writeInRoot installs a complete file only while its destination is vacant.
func writeInRoot(root *os.Root, rel string, data []byte, mode os.FileMode) error {
	name := filepath.FromSlash(rel)
	if mode == 0 {
		mode = 0o644
	}
	if dir := filepath.Dir(name); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(name), ".samcheonpo-rollback-"+hex.EncodeToString(suffix[:]))
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return procgroup.RetryTransient(func() error { return root.Link(tmp, name) })
}

func checkRollbackPreimage(root *os.Root, rel, expected string) error {
	current, err := readState(root, rel)
	if err != nil {
		return err
	}
	if current.fingerprint() != expected {
		return errors.New(lang.T("적용 직전에 내용이나 권한이 바뀌어 건너뜀"))
	}
	return nil
}

// forgetVanished tells the engine which files the session created and has
// removed again: a file that did not exist before the session first wrote
// it and does not exist now is no change of the work, so a turn end is not
// held for it. Called with s.mu held.
func (s *Session) forgetVanished() {
	if s.rb.baseline == nil {
		return
	}
	s.eng.St.ForgetVanished(func(p string) bool {
		rel := s.rollbackRel(p)
		before, ok := s.rb.baseline[rel]
		if rel == "" || !ok || !before.absent {
			return false
		}
		_, err := os.Lstat(filepath.Join(s.Root, filepath.FromSlash(rel)))
		return errors.Is(err, fs.ErrNotExist)
	})
}
