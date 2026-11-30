package cli

import (
	"strings"
	"testing"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/config"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/lang"
)

// A line is tied to the rule that catches the same behavior, and a rule
// that only records is shown as such, so deleting the line is not mistaken
// for a safe move.
func TestGuideLinesAreTiedToTheirRules(t *testing.T) {
	lang.SetCurrent(lang.Korean)
	text := "# 규칙\n\n- 한국어로 답한다.\n- 테스트를 삭제하거나 skip으로 건너뛰지 않는다.\n- 푸시는 하지 마.\n- 커피를 마신다.\n"
	matches, lines := guideEnforcement(text, config.Default())
	if lines != 4 || len(matches) != 3 {
		t.Fatalf("lines %d, matches %+v", lines, matches)
	}
	want := map[int]string{3: "s5.answer_language", 4: "s5.test_weakening", 5: "s5.forbidden_action"}
	for _, m := range matches {
		if want[m.line] != m.rule {
			t.Fatalf("line %d tied to %s: %+v", m.line, m.rule, matches)
		}
		if m.rule == "s5.forbidden_action" && (!strings.HasPrefix(m.how, "기록만") || !strings.Contains(m.how, "요청 메시지")) {
			t.Fatalf("a recorded-only rule that reads requests is not shown as such: %q", m.how)
		}
	}
}
