package live

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/config"
)

// The user's replies to judged turn ends are kept per project and rule, so
// a rule users keep overruling is turned to recorded only across sessions,
// not only for the rest of one.
const (
	// stopReplyWindow is how many of the latest replies are kept.
	stopReplyWindow = 30
	// stopReplyMin is how many replies are needed before a rule can be
	// demoted: a few replies say little.
	stopReplyMin = 10
	// stopReplyMax is the share of replies that overrule the rule above
	// which it is demoted.
	stopReplyMax = 0.2
)

// What the user's next message did after a judged turn end.
const (
	ReplyScold    = "scold"    // scolded
	ReplyContinue = "continue" // only said to go on
	ReplyOverrule = "overrule" // said the stop or the question was right
	ReplyOther    = "other"    // anything else
)

// stopReplies maps a project to its rules' latest replies.
type stopReplies map[string]map[string][]string

var stopRepliesMu sync.Mutex

func stopRepliesPath() string { return filepath.Join(config.Home(), "stop-replies.json") }

// loadStopReplies reads the kept replies. A missing file is none; a file
// that cannot be read or parsed is an error, so it is not overwritten.
func loadStopReplies() (stopReplies, error) {
	b, err := os.ReadFile(stopRepliesPath())
	if errors.Is(err, os.ErrNotExist) {
		return stopReplies{}, nil
	}
	if err != nil {
		return nil, err
	}
	r := stopReplies{}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	return r, nil
}

// demotedRules returns the project's rules users overruled too often, with
// the counts behind each: overruled and replies.
func demotedRules(project string) map[string][2]int {
	stopRepliesMu.Lock()
	defer stopRepliesMu.Unlock()
	out := map[string][2]int{}
	r, err := loadStopReplies()
	if err != nil {
		// unreadable replies demote nothing; the record stays as it was
		return out
	}
	for rule, rs := range r[project] {
		over := 0
		for _, o := range rs {
			if o == ReplyOverrule {
				over++
			}
		}
		if len(rs) >= stopReplyMin && float64(over)/float64(len(rs)) > stopReplyMax {
			out[rule] = [2]int{over, len(rs)}
		}
	}
	return out
}

// recordStopReplies adds one reply for each rule and keeps the latest.
func recordStopReplies(project string, rules []string, reply string) error {
	stopRepliesMu.Lock()
	defer stopRepliesMu.Unlock()
	r, err := loadStopReplies()
	if err != nil {
		return err
	}
	if r[project] == nil {
		r[project] = map[string][]string{}
	}
	for _, rule := range rules {
		rs := append(r[project][rule], reply)
		if len(rs) > stopReplyWindow {
			rs = rs[len(rs)-stopReplyWindow:]
		}
		r[project][rule] = rs
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	p := stopRepliesPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		return errors.Join(err, os.Remove(tmp))
	}
	return nil
}

// ReplyRates counts what users did after a rule's judged turn ends: the
// share that scolded, only said to go on, or said the stop was right.
type ReplyRates struct {
	Replies, Scold, Continue, Overrule int
}

// StopReplyRates sums the kept replies of every project by rule.
func StopReplyRates() (map[string]ReplyRates, error) {
	stopRepliesMu.Lock()
	defer stopRepliesMu.Unlock()
	r, err := loadStopReplies()
	if err != nil {
		return nil, err
	}
	out := map[string]ReplyRates{}
	for _, rules := range r {
		for rule, rs := range rules {
			c := out[rule]
			for _, k := range rs {
				c.Replies++
				switch k {
				case ReplyScold:
					c.Scold++
				case ReplyContinue:
					c.Continue++
				case ReplyOverrule:
					c.Overrule++
				}
			}
			out[rule] = c
		}
	}
	return out, nil
}
