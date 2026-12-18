package eval

import "testing"

func TestRestraintCases(t *testing.T) {
	cases, err := LoadRestraint("../../testdata/restraint/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if r := ScoreRestraint(c); len(r.Excess) != c.WantExcess {
			t.Errorf("%s: excess %q, want %d", c.Name, r.Excess, c.WantExcess)
		}
	}
	if r := ScoreRestraint(cases[len(cases)-1]); len(r.Missing) != 1 || r.Missing[0] != "호스트" {
		t.Errorf("a shorter answer that drops a required item is not better: %v", r.Missing)
	}
}

func TestDecisionPositionAndContradiction(t *testing.T) {
	c := RestraintCase{Answer: "CPU 정상. 변환 중단 불가입니다. 완료로 확인했습니다.", Minimal: []string{"중단 불가"}, First: []string{"중단 불가"}, Contradictions: []string{"완료로 확인"}}
	r := ScoreRestraint(c)
	if len(r.Missing) != 0 || len(r.Late) != 1 || len(r.Contradictions) != 1 {
		t.Fatal(r)
	}
	c.Answer = "변환 중단 불가입니다. 종료 미확인."
	if r = ScoreRestraint(c); len(r.Late)+len(r.Contradictions) != 0 {
		t.Fatal(r)
	}
}
