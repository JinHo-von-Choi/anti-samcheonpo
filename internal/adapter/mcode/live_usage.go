package mcode

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/fp"
)

// UsageSource resolves a native message stream only through a matching
// manifest in the MiniMax session store. Hook-compatible transcripts use
// another format and can disappear as soon as the hook returns.
func UsageSource(root, reference, session string, now time.Time) string {
	if session == "" {
		return ""
	}
	within, err := filepath.Abs(root)
	if err != nil {
		return ""
	}
	check := func(dir string) string {
		dir, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return ""
		}
		rel, err := filepath.Rel(within, dir)
		if err != nil || !filepath.IsLocal(rel) {
			return ""
		}
		manifestPath := filepath.Join(dir, "manifest.json")
		if st, err := os.Lstat(manifestPath); err != nil || !st.Mode().IsRegular() {
			return ""
		}
		manifest, err := os.Open(manifestPath)
		if err != nil {
			return ""
		}
		defer manifest.Close()
		var identity struct {
			ID string `json:"sessionId"`
		}
		if json.NewDecoder(io.LimitReader(manifest, 64<<10)).Decode(&identity) != nil || identity.ID != session {
			return ""
		}
		path := filepath.Join(dir, "messages.jsonl")
		if stat, err := os.Lstat(path); err == nil && stat.Mode().IsRegular() {
			return path
		}
		return ""
	}
	within, err = filepath.EvalSymlinks(within)
	if err != nil {
		return ""
	}
	if filename := filepath.Base(reference); filename == "messages.jsonl" || filename == "display.jsonl" {
		if p := check(filepath.Dir(reference)); p != "" {
			return p
		}
	}
	for days := 0; days < 2; days++ {
		day := filepath.Join(within, now.AddDate(0, 0, -days).Format("2006/01/02"))
		entries, _ := os.ReadDir(day)
		for _, entry := range entries {
			if entry.IsDir() {
				if p := check(filepath.Join(day, entry.Name())); p != "" {
					return p
				}
			}
		}
	}
	return ""
}

type UsageRecord struct {
	Ref   string
	At    time.Time
	Usage event.Usage
}

// LiveUsage reads only newly appended native records. A partial line stays
// pending. A replaced or truncated stream cannot silently restart accounting.
type LiveUsage struct {
	Path       string
	offset     int64
	identity   os.FileInfo
	skipping   bool
	incomplete bool
}

// Incomplete reports whether a record exceeded the bounded parser.
func (t *LiveUsage) Incomplete() bool { return t.incomplete }

func (t *LiveUsage) Poll(maxBytes int64) ([]UsageRecord, bool, error) {
	f, err := os.Open(t.Path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if !stat.Mode().IsRegular() || stat.Size() < t.offset ||
		t.identity != nil && !os.SameFile(t.identity, stat) {
		return nil, false, os.ErrInvalid
	}
	t.identity = stat
	if stat.Size() == t.offset {
		return nil, false, nil
	}
	if _, err := f.Seek(t.offset, io.SeekStart); err != nil {
		return nil, false, err
	}
	r := bufio.NewReaderSize(io.LimitReader(f, maxBytes), 256<<10)
	var result []UsageRecord
	for {
		b, err := r.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			// Leave room for the parser's bounded max line. The rest of
			// this oversized record is skipped across poll boundaries.
			t.offset += int64(len(b))
			t.skipping = true
			t.incomplete = true
			continue
		}
		if err != nil {
			if err != io.EOF {
				return result, false, err
			}
			end := t.offset + int64(len(b))
			if t.skipping {
				t.offset = end
			}
			return result, len(b) > 0 || stat.Size() > end, nil
		}
		prev := t.offset
		t.offset += int64(len(b))
		if t.skipping {
			t.skipping = false
			continue
		}
		var l line
		if !bytes.Contains(b, []byte(`"usage"`)) || json.Unmarshal(b, &l) != nil || l.Message.Role != "assistant" {
			continue
		}
		m := l.Message
		at := stamp(m.Timestamp)
		if m.Usage == nil || at.IsZero() {
			continue
		}
		usage := event.Usage{In: m.Usage.Input, Out: m.Usage.Output, CacheRead: m.Usage.CacheRead, CacheWrite: m.Usage.CacheWrite, Model: m.Model}
		if usage.Total() > 0 && usage.In >= 0 && usage.Out >= 0 && usage.CacheRead >= 0 && usage.CacheWrite >= 0 {
			ref := "source-hash:" + fp.Hash("mcode-usage", t.Path, string(b), strconv.FormatInt(prev, 10))
			result = append(result, UsageRecord{Ref: ref, At: at, Usage: usage})
		}
	}
}
