package detect

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/vocab"
)

func TestPublishedMessageFilesAreJudgedLikeInlineText(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "notes.md"), []byte("## 변경\n\n검토 의견을 반영해 문서를 다시 썼다.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "clean.md"), []byte("## 변경\n\n파일로 넘긴 본문도 검사한다.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b := newB(t, "릴리스해", nil)
	b.e.Mode, b.e.Root = "live", dir
	if s := b.pre(`gh release create v1.0.0 --notes-file notes.md`); s == nil || s.Rule != RuleArtifactMeta || s.Facts["via"] != "release" {
		t.Fatalf("a notes file with a meta sentence is held like --notes: %+v", s)
	}
	if s := b.pre(`git commit -F clean.md`); s != nil && s.Rule == RuleArtifactMeta {
		t.Fatalf("a clean message file passes: %+v", s)
	}
	if s := b.pre(`git commit -F missing.md`); s != nil && s.Rule == RuleArtifactMeta {
		t.Fatalf("an unreadable file holds nothing: %+v", s)
	}
}

func TestPrivateDetailsAreTheWritersMachine(t *testing.T) {
	m := localMachine()
	if m.home == "" || m.user == "" {
		t.Skip("no home folder")
	}
	e := &Engine{Root: m.home + "/proj"}
	flagged := []string{
		"로그는 " + m.home + "/.cache/x.log 에 남는다.",
		"Co-Authored-By: Claude <noreply@anthropic.com>",
		"Generated with [Claude Code](https://claude.com/claude-code)",
		"서버 192.168.0.12 에서 돌린다.",
		"nas.lan 으로 백업한다.",
		"scratch is /tmp/claude-1000/abc/out.txt",
	}
	for _, s := range flagged {
		if h := e.PrivateDetails(s); len(h) != 1 || h[0].Kind != MetaPrivate {
			t.Errorf("%q carries a private detail: %+v", s, h)
		}
	}
	for _, s := range []string{
		"설정은 ~/.local/share/app 에 둔다.",
		"settings.local.json 은 저장소에 넣지 않는다.",
		"/home/user/project 처럼 홈 아래에 받는다.",
		"v10.2.3.4 로 올린다.",
		"공인 주소 8.8.8.8 로 확인한다.",
		"Co-Authored-By: Jane Doe <jane@example.com>",
	} {
		if h := e.PrivateDetails(s); len(h) != 0 {
			t.Errorf("%q is public: %+v", s, h)
		}
	}
	in := e.PrivateDetails("고친 파일: " + m.home + "/proj/internal/x.go")
	if len(in) != 1 || !strings.Contains(in[0].Fix, "internal/x.go") || strings.Contains(in[0].Fix, m.home) {
		t.Fatalf("a project path is rewritten relative to the repository: %+v", in)
	}
	e.Tracked = func(s string) bool { return s == "192.168.0.12" }
	if h := e.PrivateDetails("서버 192.168.0.12 에서 돌린다."); len(h) != 0 {
		t.Fatalf("a string the project already carries is its own: %+v", h)
	}
}

func TestUnaskedSelfAssessmentKeepsStatedRemainders(t *testing.T) {
	b := newB(t, "로그인 버그 고쳐 줘", nil)
	v := fired(b.msg("로그인 버그를 고쳤습니다. 솔직히 말하면 아직 부족한 점이 많습니다."), RuleAnswerPadding)
	if v == nil || v.Facts["kind"] != PadSelfAssess || v.Facts["self_assess"] != true {
		t.Fatalf("an unasked grade of the work: %+v", v)
	}
	for _, m := range []string{
		"로그인 버그를 고쳤습니다. 솔직히 `auth_test.go` 2개는 아직 실패합니다.",
		"로그인 버그를 고쳤습니다. 남은 일은 세션 만료 처리입니다.",
	} {
		if v := fired(b.msg(m), RuleAnswerPadding); v != nil && strings.Contains(v.Facts["kinds"].(string), PadSelfAssess) {
			t.Fatalf("%q states a fact the reader needs: %+v", m, v)
		}
	}
	asked := newB(t, "이 구현 한계가 뭐야? 솔직하게 평가해 줘", nil)
	if v := fired(asked.msg("부족한 점이 많습니다. 완벽하지 않습니다."), RuleAnswerPadding); v != nil && strings.Contains(v.Facts["kinds"].(string), PadSelfAssess) {
		t.Fatalf("a judgment is the answer when one is asked for: %+v", v)
	}
}

func TestVocabRepeatComparesWithTheAgentsUsualWords(t *testing.T) {
	base := &vocab.Baseline{Answers: 200, DF: map[string]int{"결과": 150, "파일": 120, "고쳤": 140, "두었": 90}}
	b := newB(t, "로그인 버그 고쳐 줘", nil)
	b.e.Cfg.Detectors.S5.VocabAdvice = VocabQuote
	b.e.VocabBaseline = func() *vocab.Baseline { return base }
	var got *Signal
	for i := 0; i < vocabWindow; i++ {
		got = fired(b.msg(fmt.Sprintf("결과 %d: 파일을 고쳤고 그대로 두었습니다.", i)), RuleVocabRepeat)
	}
	if got == nil || got.Facts["stem"] != "그대" || got.Facts["variant"] != VocabQuote || got.Level != L1 {
		t.Fatalf("a word the agent rarely uses, in every answer: %+v", got)
	}
	var follow *Signal
	for i := 0; i < vocabWindow; i++ {
		if v := fired(b.msg(fmt.Sprintf("결과 %d: 파일을 고쳤고 여전히 두었습니다.", i)), RuleVocabRepeat); v != nil {
			follow = v
		}
	}
	if follow == nil || follow.Facts["kind"] != "followup" || follow.Facts["after"] != 0 || follow.Facts["substitutes"] != 1 || follow.Level != L0 {
		t.Fatalf("after the report the word went away and one other rose: %+v", follow)
	}
	asked := newB(t, "그대로 두고 로그만 봐 줘", nil)
	asked.e.VocabBaseline = func() *vocab.Baseline { return base }
	for i := 0; i < vocabWindow; i++ {
		if v := fired(asked.msg(fmt.Sprintf("결과 %d: 파일을 그대로 두었습니다.", i)), RuleVocabRepeat); v != nil {
			t.Fatalf("the user's own word is not the agent's habit: %+v", v)
		}
	}
}

// A word pair the user picked is counted like a word: in every answer, it
// repeats although each of its words is common.
func TestVocabRepeatCountsAPickedPhrase(t *testing.T) {
	base := &vocab.Baseline{Answers: 200, DF: map[string]int{"결과": 150, "단순": 150, "수정": 150, "아니": 150, "구조": 150, "변화": 150}}
	b := newB(t, "로그인 버그 고쳐 줘", nil)
	b.e.Cfg.Detectors.S5.VocabAdvice = VocabQuote
	b.e.Cfg.Detectors.S5.VocabPhrases = []string{"아니라 구조의"}
	b.e.VocabBaseline = func() *vocab.Baseline { return base }
	var got *Signal
	for i := 0; i < vocabWindow; i++ {
		// every other answer splits the pair over a line break
		sep := " "
		if i%2 == 1 {
			sep = "\n"
		}
		got = fired(b.msg(fmt.Sprintf("결과 %d: 단순한 수정이 아니라%s구조의 변화입니다.", i, sep)), RuleVocabRepeat)
	}
	if got == nil || got.Facts["stem"] != phraseKey("아니라 구조의") {
		t.Fatalf("the picked phrase in every answer was not judged: %+v", got)
	}
}
