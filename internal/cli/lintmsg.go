package cli

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/config"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/detect"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/lang"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/live"
)

// errLint is returned when the message has candidates. The lines are
// already printed, so its text is empty and only the exit status is left.
var errLint = errors.New("")

func lintMessageCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "lint-message <file>",
		Short: lang.T("커밋 메시지 파일에서 작업 경위와 개인 환경 정보를 찾는다 (git commit-msg 훅용)"),
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			b, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			root, _ := os.Getwd()
			e := detect.NewEngine(config.Default(), nil, false, "live", root, "lint-message", "")
			e.Tracked = live.TrackedLookup(root)
			hits := e.PublicHits(commitMessageText(string(b)))
			if len(hits) == 0 {
				return nil
			}
			w := cmd.ErrOrStderr()
			fmt.Fprintf(w, lang.T("[삼천포] 커밋 메시지에 다른 사람이 읽을 필요가 없는 줄 %d개가 있다:\n"), len(hits))
			for _, h := range hits {
				if h.Fix != "" {
					fmt.Fprintf(w, lang.T("- %s\n  → 고친 문장: %s\n"), h.Sentence, h.Fix)
				} else {
					fmt.Fprintf(w, lang.T("- %s\n  → 삭제\n"), h.Sentence)
				}
			}
			fmt.Fprintln(w, lang.T("커밋 메시지에는 바뀐 동작만 쓴다. 고친 뒤 다시 커밋한다."))
			return errLint
		},
	}
}

// commitMessageText is the message git keeps: comment lines are dropped and
// everything below the scissors line is the diff shown for reference.
func commitMessageText(s string) string {
	var keep []string
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(l, "# ") && strings.Contains(l, ">8") {
			break
		}
		if strings.HasPrefix(l, "#") {
			continue
		}
		keep = append(keep, l)
	}
	return strings.Join(keep, "\n")
}
