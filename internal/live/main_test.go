package live

import (
	"os"
	"testing"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/vocab"
)

// Fixtures use English prompts and assert the Korean messages; language
// selection has its own test.
func TestMain(m *testing.M) {
	os.Setenv("SAMCHEONPO_LANGUAGE", "ko")
	// fixtures start a process and stop right away
	leftoverMinAge = 0
	// the user's word baseline is never read or rebuilt
	vocabLoad = func(string, string) (*vocab.Baseline, error) { return nil, nil }
	vocabBuild = func(string, time.Time) *vocab.Baseline { return nil }
	os.Exit(m.Run())
}
