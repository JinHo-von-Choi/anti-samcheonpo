// Package vocabbuild builds an agent's word baseline from its transcripts.
package vocabbuild

import (
	"os"
	"sort"
	"strings"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/reproach"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/sources"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/vocab"
)

// A build reads the newest transcripts first, up to maxFiles files and
// maxBytes in all, and skips a file over maxFileBytes: a long session's
// transcript is mostly tool output, and the answers of the other sessions
// make the same baseline faster.
const (
	maxFiles     = 400
	maxBytes     = 1 << 30
	maxFileBytes = 200 << 20
)

// messages reads the user messages of a transcript, each with the agent's
// last text before it.
func messages(f sources.File) []reproach.Message {
	fh, err := os.Open(f.Path)
	if err != nil {
		return nil
	}
	defer fh.Close()
	switch f.Agent {
	case "claude":
		return reproach.ReadClaude(fh)
	case "codex":
		return reproach.ReadCodex(fh)
	}
	return nil
}

// Answers returns the agent's answers in a transcript: the last text before
// each user message, which is what the user read.
func Answers(f sources.File) []string {
	return answersOf(messages(f))
}

func answersOf(msgs []reproach.Message) []string {
	var out []string
	for i, m := range msgs {
		// a user message after no new answer repeats the previous one
		if m.Before != "" && (i == 0 || m.Before != msgs[i-1].Before) {
			out = append(out, m.Before)
		}
	}
	return out
}

// Build counts the agent's answers in transcripts modified within Window.
// Only the word counts are kept; no text of an answer is stored.
func Build(agent string, now time.Time) *vocab.Baseline {
	files := sources.Find(agent, now.Add(-vocab.Window), sources.ClaudeDir(), sources.CodexDir())
	sort.Slice(files, func(i, j int) bool { return files[i].MTime > files[j].MTime })
	if len(files) > maxFiles {
		files = files[:maxFiles]
	}
	b := &vocab.Baseline{Agent: agent, Built: now, DF: map[string]int{}}
	var read int64
	var agentPairs, userPairs vocab.PhraseCounter
	for _, f := range files {
		if f.Agent != agent || f.Size > maxFileBytes {
			continue
		}
		if read += f.Size; read > maxBytes {
			break
		}
		msgs := messages(f)
		for _, a := range answersOf(msgs) {
			b.Answers++
			for s := range vocab.Words(a) {
				b.DF[s]++
			}
			agentPairs.Add(a)
		}
		for _, m := range msgs {
			// the user's own longer messages are the writing to compare
			// with; a command or a pasted block is not
			if !m.Command && vocab.LongUserText(m.Text) && !strings.Contains(m.Text, "<pasted_content") {
				userPairs.Add(m.Text)
			}
		}
	}
	b.UserMsgs = userPairs.Texts
	b.Phrases = vocab.Phrases(&agentPairs, &userPairs)
	for s, n := range b.DF {
		if n < 2 {
			delete(b.DF, s) // a word used once is as good as unseen
		}
	}
	return b
}
