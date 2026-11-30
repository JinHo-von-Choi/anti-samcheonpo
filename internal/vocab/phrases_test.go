package vocab

import (
	"strings"
	"testing"
)

// A pair the answers keep using and the user's own writing does not is a
// candidate; with too little of the user's writing there is none.
func TestPhrasesCompareAnswersWithTheUsersWriting(t *testing.T) {
	var agent, user PhraseCounter
	for i := 0; i < 40; i++ {
		agent.Add("이것은 단순한 수정이 아니라 구조의 변화입니다. 결과를 확인했습니다.")
	}
	for i := 0; i < 10; i++ {
		agent.Add("결과를 확인했습니다.")
	}
	long := strings.Repeat("결과를 확인했습니다. 다음 작업을 진행한다. ", 10)
	for i := 0; i < MinUserMsgs-1; i++ {
		user.Add(long)
	}
	if got := Phrases(&agent, &user); got != nil {
		t.Fatalf("candidates from too few user messages: %+v", got)
	}
	user.Add(long)
	got := Phrases(&agent, &user)
	var texts []string
	for _, p := range got {
		texts = append(texts, p.Text)
	}
	if !strings.Contains(strings.Join(texts, "|"), "아니라 구조의") || strings.Contains(strings.Join(texts, "|"), "결과를 확인했습니다") {
		t.Fatalf("candidates %v", texts)
	}
}

// The answers' polite endings are not a habit: "수 있습니다" in the answers
// and "수 있다" in the user's writing are the same pair.
func TestPhrasesSetPolitenessAside(t *testing.T) {
	var agent, user PhraseCounter
	for i := 0; i < 40; i++ {
		agent.Add("그 방법으로 고칠 수 있습니다.")
	}
	for i := 0; i < MinUserMsgs; i++ {
		user.Add(strings.Repeat("이 방법으로 고칠 수 있다. ", 20))
	}
	for _, p := range Phrases(&agent, &user) {
		if strings.Contains(p.Text, "수 있습니다") {
			t.Fatalf("a polite ending read as a habit: %+v", p)
		}
	}
}
