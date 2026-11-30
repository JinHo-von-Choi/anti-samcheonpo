package vocab

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// Window is how far back a baseline reads an agent's answers.
const Window = 30 * 24 * time.Hour

// MinAnswers is the number of answers a baseline needs before a rate read
// from it means anything.
const MinAnswers = 50

// Stale is the age after which a baseline is rebuilt.
const Stale = 7 * 24 * time.Hour

// Baseline is how often an agent's answers use each word over a period.
type Baseline struct {
	Agent   string         `json:"agent"`
	Built   time.Time      `json:"built"`
	Answers int            `json:"answers"`
	DF      map[string]int `json:"df"` // answers containing the word
	// Phrases are word pairs the answers use far more than the user's own
	// long messages; UserMsgs is how many of those messages were read.
	Phrases  []Phrase `json:"phrases,omitempty"`
	UserMsgs int      `json:"user_msgs,omitempty"`
}

// Rate is the share of answers that use a word. An unseen word gets half an
// answer, so a word the agent never used still has a finite rate.
func (b *Baseline) Rate(stem string) float64 {
	if b == nil || b.Answers == 0 {
		return 0
	}
	return (float64(b.DF[stem]) + 0.5) / float64(b.Answers+1)
}

// Usable reports a baseline with enough answers to compare against.
func (b *Baseline) Usable() bool { return b != nil && b.Answers >= MinAnswers }

// Path is where an agent's baseline is kept.
func Path(home, agent string) string { return filepath.Join(home, "vocab", agent+".json") }

// Load reads an agent's baseline; a missing file is (nil, nil).
func Load(home, agent string) (*Baseline, error) {
	data, err := os.ReadFile(Path(home, agent))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var b Baseline
	if err := json.Unmarshal(data, &b); err != nil {
		return nil, err
	}
	return &b, nil
}

// Save writes the baseline next to the ledger, replacing the old one whole.
func (b *Baseline) Save(home string) error {
	p := Path(home, b.Agent)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}
