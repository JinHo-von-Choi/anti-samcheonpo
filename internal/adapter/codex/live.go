package codex

import (
	"bytes"
	"encoding/json"
	"os"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/adapter"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/adapter/claude"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/cost"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/fp"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/verification"
)

// Tracker follows a growing rollout file during a live session: token usage
// deltas (from token_count totals) and command exit codes (from
// item_completed CommandExecution, keyed by the same id the hooks see as
// tool_use_id).
type Tracker struct {
	Path         string
	Offset       int64
	Model        string
	Quota        *cost.Quota
	last         tokenUsage
	Exits        map[string]int
	changedExits []string
	EmptyChecks  map[string]bool
	ExitEvidence map[string]event.Execution
	buf          []byte
}

// NewTracker creates a tracker that skips usage already in the file (earlier
// runs of a resumed session) but remembers the running totals and model.
func NewTracker(path string) *Tracker {
	t := &Tracker{Path: path, Exits: map[string]int{}}
	_, _ = t.Poll()
	return t
}

// TakeExitChanges returns newly completed call IDs, including completions
// read while opening a resumed session. Exits retains results for early arrivals.
func (t *Tracker) TakeExitChanges() []string {
	ids := t.changedExits
	t.changedExits = nil
	return ids
}

// Poll reads new complete lines and returns usage deltas in order.
func (t *Tracker) Poll() ([]event.Usage, error) {
	f, err := os.Open(t.Path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	rd, err := adapter.TranscriptReader(f, t.Offset)
	if err != nil || rd == nil {
		return nil, err
	}
	var out []event.Usage
	for {
		line, err := claude.ReadLine(rd, &t.buf)
		if err != nil {
			break // a partial last line is read again next time
		}
		t.Offset += int64(len(line))
		if u, ok := t.feed(line); ok {
			out = append(out, u)
		}
	}
	return out, nil
}

var (
	bTokenCount = []byte(`"token_count"`)
	bTurnCtx    = []byte(`"turn_context"`)
)

func (t *Tracker) feed(line []byte) (event.Usage, bool) {
	switch {
	case bytes.Contains(line, bTokenCount):
		var r struct {
			Payload struct {
				RateLimits json.RawMessage `json:"rate_limits"`
				Info       *struct {
					Total tokenUsage `json:"total_token_usage"`
				} `json:"info"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &r) != nil {
			return event.Usage{}, false
		}
		if len(r.Payload.RateLimits) > 0 {
			t.Quota = parseQuota(r.Payload.RateLimits)
		}
		if r.Payload.Info == nil {
			return event.Usage{}, false
		}
		tot := r.Payload.Info.Total
		if tot.Total <= t.last.Total {
			return event.Usage{}, false
		}
		d := tokenUsage{In: tot.In - t.last.In, Cached: tot.Cached - t.last.Cached, CacheW: tot.CacheW - t.last.CacheW, Out: tot.Out - t.last.Out}
		t.last = tot
		return event.Usage{In: max(0, d.In-d.Cached), CacheRead: max(0, d.Cached), CacheWrite: max(0, d.CacheW), Out: max(0, d.Out), Model: t.Model}, true
	case bytes.Contains(line, bItemCompleted) && bytes.Contains(line, bCmdExec):
		var r struct {
			Type      string    `json:"type"`
			Timestamp time.Time `json:"timestamp"`
			Payload   struct {
				Type string `json:"type"`
				Item struct {
					Type     string `json:"type"`
					Output   string `json:"aggregated_output"`
					Stdout   string `json:"stdout"`
					Stderr   string `json:"stderr"`
					ID       string `json:"id"`
					ExitCode *int   `json:"exit_code"`
				} `json:"item"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &r) == nil && r.Type == "event_msg" && r.Payload.Type == "item_completed" && r.Payload.Item.Type == "CommandExecution" && r.Payload.Item.ID != "" && r.Payload.Item.ExitCode != nil {
			if t.Exits == nil {
				t.Exits = map[string]int{}
			}
			if t.ExitEvidence == nil {
				t.ExitEvidence = map[string]event.Execution{}
			}
			it := r.Payload.Item
			output := it.Output
			if output == "" {
				output = it.Stdout + "\n" + it.Stderr
			}
			empty := *it.ExitCode == 0 && verification.EmptyTestRun(output)
			if code, seen := t.Exits[it.ID]; !seen || code != *it.ExitCode || t.EmptyChecks[it.ID] != empty {
				t.changedExits = append(t.changedExits, it.ID)
			}
			if empty {
				if t.EmptyChecks == nil {
					t.EmptyChecks = map[string]bool{}
				}
				t.EmptyChecks[it.ID] = true
			} else {
				delete(t.EmptyChecks, it.ID)
			}
			t.Exits[r.Payload.Item.ID] = *r.Payload.Item.ExitCode
			t.ExitEvidence[r.Payload.Item.ID] = event.Execution{State: "exited", ExitSource: "rollout", CallID: r.Payload.Item.ID, ObservedAt: r.Timestamp, SourceDigest: fp.Hash(string(line))}
		}
	case bytes.Contains(line, bTurnCtx):
		var r struct {
			Payload struct {
				Model string `json:"model"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &r) == nil && r.Payload.Model != "" {
			t.Model = r.Payload.Model
		}
	}
	return event.Usage{}, false
}
