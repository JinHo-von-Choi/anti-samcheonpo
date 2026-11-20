package vocab

import "testing"

func TestWordsCountTheAgentsOwnWording(t *testing.T) {
	w := Words("설정을 다시 확인합니다. 다시 확인했다. `go test ./...` 결과는 internal/x.go 에 있다. handleRequest 를 고쳤다.")
	if _, ok := w["확인"]; !ok {
		t.Fatalf("endings come off so one word is counted once: %v", w)
	}
	if _, ok := w["다시"]; !ok {
		t.Fatalf("an adverb is a word: %v", w)
	}
	for _, s := range []string{"go", "test", "internal", "handlerequest", "handleRequest"} {
		if _, ok := w[s]; ok {
			t.Errorf("code, paths and identifiers are not the agent's wording: %q in %v", s, w)
		}
	}
}
