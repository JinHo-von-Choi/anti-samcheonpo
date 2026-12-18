package detect

import (
	"fmt"
	"testing"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/config"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
)

func BenchmarkVerifiedSince(b *testing.B) {
	eng := NewEngine(config.Default(), nil, false, "live", "/p", "s", "")
	st := eng.St
	st.prodPaths = make(map[string]bool)
	for i := range 1500 {
		path := fmt.Sprintf("pkg/f%d.go", i)
		st.prodPaths[path] = true
		st.Events = append(st.Events, &event.Event{Seq: int64(i + 1), Category: event.CatProduce, Paths: []string{path}})
	}
	run := shellRun("go test ./...", 0, "ok", 0)
	run.Seq = int64(len(st.Events) + 1)
	st.Events = append(st.Events, run)
	b.ReportAllocs()
	for b.Loop() {
		if !eng.VerifiedSince(run.Seq - 1) {
			b.Fatal("suite missed a changed path")
		}
	}
}

func TestVerifiedSinceRequiresTheLatestResultForEachPath(t *testing.T) {
	b := newB(t, "코드를 수정해 줘", nil)
	b.write("a/a.go", "1", []string{"package a"}, nil)
	b.write("b/b.go", "1", []string{"package b"}, nil)
	b.verify("go test ./...", 0, nil)
	if !b.e.VerifiedSince(1) {
		t.Fatal("a passing suite covers both paths")
	}
	b.write("b/b.go", "2", []string{"func f() {}"}, nil)
	b.verify("go test ./a", 0, nil)
	if b.e.VerifiedSince(1) {
		t.Fatal("check for a covered a later edit to b")
	}
	b.verify("go test ./b", 0, nil)
	if !b.e.VerifiedSince(1) {
		t.Fatal("separate checks must cover both paths")
	}
	b.verify("go test ./a", 1, []string{"TestA"})
	if b.e.VerifiedSince(1) {
		t.Fatal("an old success masked a later failure")
	}
	b.e.VerificationStart = b.ts
	if !b.e.VerifiedSince(1) {
		t.Fatal("writes before the new goal held it open")
	}
}

func TestVerificationScopeAtStop(t *testing.T) {
	for _, tc := range []struct {
		cmd, dir, out string
		ok            bool
	}{
		{"go test ./pkg", "", "ok", true},
		{"/opt/go/bin/go test ./pkg -count=1", "", "ok", true},
		{"PATH=$HOME/bin:$PATH go test -run TestFresh ./pkg", "", "ok", true},
		{"env CI=1 go test ./...", "pkg", "ok", true},
		{"go test ./...", "other", "ok", false},
		{"go test ./pkg", "", "ok pkg [no tests to run]", false},
		{"echo go test ./pkg", "", "PASS", false},
		{"go test ./pkg || true", "", "ok", false},
	} {
		t.Run(tc.cmd+tc.dir+tc.out, func(t *testing.T) {
			b := newB(t, "구현을 고쳐 줘", nil)
			b.write("pkg/main.go", "v1", []string{"package pkg"}, nil)
			ev := shellRun(tc.cmd, 0, tc.out, 0)
			ev.Dir = tc.dir
			b.next(ev)
			if b.e.VerifiedSince(1) != tc.ok {
				t.Fatalf("check=%v, expected %t", ev, tc.ok)
			}
			if v := fired(b.msg("수정했습니다."), RuleAbandonedVerification); (v == nil) != tc.ok {
				t.Fatalf("unexpected stop decision: %+v", v)
			}
		})
	}
}
