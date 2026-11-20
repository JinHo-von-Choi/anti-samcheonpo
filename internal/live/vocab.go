package live

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/config"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/vocab"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/vocab/vocabbuild"
)

// vocabBuild and vocabLoad read the user's transcripts and saved baseline;
// tests replace them.
var (
	vocabBuild = vocabbuild.Build
	vocabLoad  = vocab.Load
)

// vocabBaselines holds one baseline per agent for the daemon's lifetime.
var vocabBaselines sync.Map // agent -> *vocabSlot

type vocabSlot struct {
	cur      atomic.Pointer[vocab.Baseline]
	building atomic.Bool
}

// vocabBaselineFor returns the agent's word baseline as the engine reads it.
// The saved baseline is loaded once; when it is missing or older than
// vocab.Stale it is rebuilt from the agent's transcripts in the background,
// so a session never waits for it. Agents whose transcripts are not read
// get nil.
func vocabBaselineFor(agent string) func() *vocab.Baseline {
	if agent != "claude" && agent != "codex" {
		return nil
	}
	v, loaded := vocabBaselines.LoadOrStore(agent, &vocabSlot{})
	slot := v.(*vocabSlot)
	if !loaded {
		if b, err := vocabLoad(config.Home(), agent); err == nil && b != nil {
			slot.cur.Store(b)
		}
	}
	if b := slot.cur.Load(); (b == nil || time.Since(b.Built) > vocab.Stale) && slot.building.CompareAndSwap(false, true) {
		go func() {
			defer slot.building.Store(false)
			nb := vocabBuild(agent, time.Now())
			if nb == nil {
				return
			}
			_ = nb.Save(config.Home())
			slot.cur.Store(nb)
		}()
	}
	return slot.cur.Load
}
