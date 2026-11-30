package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/cost"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/lang"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/ledger"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/live"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/sources"
)

// affirmRe finds a next message that only says yes: the user had to
// answer a question whose answer they already gave.
var affirmRe = regexp.MustCompile(`(?i)^\s*(?:응|어|네|예|ㅇㅇ|ㅇ|그래|좋아|해|해줘|해 줘|진행해|진행|계속|계속해|계속 진행해|마저 해|이어서 해|고|고고|ㄱㄱ|ㄱ|ok|okay|yes|yep|go|go ahead|do it|continue)[\s.!~ㅇ]*$`)

// replayTally counts, per rule, the turns it judged and what the user
// wrote next: a scolding, or a bare yes.
type replayTally struct {
	Sessions, Turns, ScoldedTurns, Compactions int
	Fired, Scolded, Affirmed                   map[string]int
	// Themed counts the turns whose next message scolds a stop with work
	// left or a needless question; Caught counts those each rule judged.
	// Plain counts the turns whose next message neither scolds nor only
	// says yes; Burden counts those each rule judged.
	Themed, Plain  int
	Caught, Burden map[string]int
	sessions       map[string]map[string]bool
	samples        map[string][]live.ReplayVerdict
}

func newReplayTally() *replayTally {
	return &replayTally{Fired: map[string]int{}, Scolded: map[string]int{}, Affirmed: map[string]int{}, Caught: map[string]int{}, Burden: map[string]int{},
		sessions: map[string]map[string]bool{}, samples: map[string][]live.ReplayVerdict{}}
}

func (t *replayTally) add(id string, r *live.ReplayResult, keep map[string]bool, perRule int) {
	t.Sessions++
	t.Turns += r.Turns
	t.Compactions += r.Compactions
	for _, m := range r.NextMessages {
		if live.Scolds(m) {
			t.ScoldedTurns++
		}
	}
	judged := map[int]map[string]bool{}
	for _, v := range r.Verdicts {
		if judged[v.Turn] == nil {
			judged[v.Turn] = map[string]bool{}
		}
		judged[v.Turn][v.Rule] = true
	}
	for i, m := range r.NextMessages {
		turn := i + 1
		switch {
		case live.ScoldsStop(m):
			t.Themed++
			for rule := range judged[turn] {
				t.Caught[rule]++
			}
		case !live.Scolds(m) && !affirmRe.MatchString(m):
			t.Plain++
			for rule := range judged[turn] {
				t.Burden[rule]++
			}
		}
	}
	seen := map[string]bool{}
	for _, v := range r.Verdicts {
		if v.Level < 1 && !keep[v.Rule] {
			continue
		}
		key := fmt.Sprintf("%s|%d", v.Rule, v.Turn)
		if seen[key] {
			continue // a rule counts once per turn
		}
		seen[key] = true
		t.Fired[v.Rule]++
		if t.sessions[v.Rule] == nil {
			t.sessions[v.Rule] = map[string]bool{}
		}
		t.sessions[v.Rule][id] = true
		if v.Next != "" && live.Scolds(v.Next) {
			t.Scolded[v.Rule]++
		}
		if affirmRe.MatchString(v.Next) {
			t.Affirmed[v.Rule]++
		}
		if keep[v.Rule] && len(t.samples[v.Rule]) < perRule {
			t.samples[v.Rule] = append(t.samples[v.Rule], v)
		}
	}
}

func (t *replayTally) print(cmd *cobra.Command, rules []string) {
	w := cmd.OutOrStdout()
	base := 0.0
	if t.Turns > 0 {
		base = float64(t.ScoldedTurns) / float64(t.Turns)
	}
	fmt.Fprintf(w, lang.T("세션 %d개, 요청 %d개, 다음 메시지가 질책인 요청 %d개(%.1f%%), 대화 압축 %d번\n"), t.Sessions, t.Turns, t.ScoldedTurns, base*100, t.Compactions)
	names := make([]string, 0, len(t.Fired))
	for r := range t.Fired {
		names = append(names, r)
	}
	sort.Slice(names, func(i, j int) bool { return t.Fired[names[i]] > t.Fired[names[j]] })
	fmt.Fprintln(w, lang.T("규칙\t판정 요청\t세션\t다음이 질책\t다음이 '응/해'뿐"))
	for _, r := range names {
		rate := float64(t.Scolded[r]) / float64(t.Fired[r])
		fmt.Fprintf(w, "%s\t%d\t%d\t%d(%.1f%%)\t%d\n", r, t.Fired[r], len(t.sessions[r]), t.Scolded[r], rate*100, t.Affirmed[r])
	}
	for _, r := range rules {
		if t.Fired[r] == 0 {
			fmt.Fprintf(w, "%s\t0\n", r)
		}
	}
	fmt.Fprintf(w, lang.T("멈춤·불필요한 질문을 꾸짖은 요청 %d개, 질책도 '응/해'도 아닌 요청 %d개\n"), t.Themed, t.Plain)
	for _, r := range rules {
		fmt.Fprintf(w, lang.T("%s: 질책 포착 %d/%d, 부담 %d/%d\n"), r, t.Caught[r], t.Themed, t.Burden[r], t.Plain)
	}
	for _, r := range rules {
		for i, v := range t.samples[r] {
			fmt.Fprintf(w, lang.T("\n--- %s 표본 %d ---\n사실: %v\n답변 끝: %s\n다음 메시지: %s\n"), r, i+1, v.Facts, tail(v.Answer, 300), head(v.Next, 200))
		}
	}
}

func tail(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > n {
		return "…" + string(r[len(r)-n:])
	}
	return string(r)
}

func head(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return string(r)
}

// liveReplayCmd replays past sessions through the live hook path in a
// folder of its own, and counts each rule's verdicts against what the user
// wrote next. Samples print to the screen only; nothing is stored.
func liveReplayCmd() *cobra.Command {
	var days, limit, samples int
	var agent, ruleList string
	c := &cobra.Command{Use: "live-replay", Short: lang.T("지난 대화 기록을 실시간 훅 경로로 다시 돌려 규칙별 판정과 그다음 사용자 메시지를 센다 (원장에 쓰지 않음)"), Args: cobra.NoArgs, SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			work, err := os.MkdirTemp("", "samcheonpo-live-replay-")
			if err != nil {
				return err
			}
			defer os.RemoveAll(work)
			home := filepath.Join(work, "home")
			if err := os.MkdirAll(home, 0o700); err != nil {
				return err
			}
			// the replayed sessions read their settings from this home; the
			// user's is put back when the command ends
			if old, ok := os.LookupEnv("SAMCHEONPO_HOME"); ok {
				defer os.Setenv("SAMCHEONPO_HOME", old)
			} else {
				defer os.Unsetenv("SAMCHEONPO_HOME")
			}
			os.Setenv("SAMCHEONPO_HOME", home)
			db, err := ledger.Open(filepath.Join(home, "ledger.db"))
			if err != nil {
				return err
			}
			defer db.Close()
			prices, err := cost.Load("")
			if err != nil {
				return err
			}
			keep := map[string]bool{}
			var rules []string
			for _, r := range strings.Split(ruleList, ",") {
				if r = strings.TrimSpace(r); r != "" {
					keep[r] = true
					rules = append(rules, r)
				}
			}
			files := sources.Find(agent, time.Now().AddDate(0, 0, -max(1, days)), claudeDir(), codexDir())
			sort.Slice(files, func(i, j int) bool { return files[i].MTime > files[j].MTime })
			if limit > 0 && len(files) > limit {
				files = files[:limit]
			}
			tally := newReplayTally()
			for i, f := range files {
				if f.Size > 50<<20 {
					continue
				}
				sess, err := sources.Parse(f)
				if err != nil || sess == nil || len(sess.Events) == 0 {
					continue
				}
				root := filepath.Join(work, fmt.Sprintf("root-%d", i))
				if err := os.MkdirAll(root, 0o700); err != nil {
					return err
				}
				res, err := live.Replay(sess, root, db, prices)
				if err != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "%s: %v\n", f.Path, err)
					continue
				}
				tally.add(sess.ID, res, keep, samples)
				os.RemoveAll(root)
			}
			tally.print(cmd, rules)
			return nil
		}}
	c.Flags().IntVar(&days, "days", 30, lang.T("읽을 기간(일)"))
	c.Flags().IntVar(&limit, "limit", 0, lang.T("최근 대화 기록 몇 개까지 (0이면 모두)"))
	c.Flags().IntVar(&samples, "samples", 0, lang.T("--rules의 규칙마다 화면에 보여 줄 표본 수"))
	c.Flags().StringVar(&agent, "agent", "claude", "claude, codex")
	c.Flags().StringVar(&ruleList, "rules", "", lang.T("기록만(L0) 판정도 세고 표본을 볼 규칙, 쉼표로 구분"))
	return c
}
