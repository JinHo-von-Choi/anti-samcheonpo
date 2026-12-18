package analyze

import (
	"fmt"
	"testing"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/event"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/fp"
)

func BenchmarkVirtualWS(b *testing.B) {
	for _, tc := range []struct {
		name   string
		stride int
	}{{"ordered", 1}, {"scattered", 317}} {
		b.Run(tc.name, func(b *testing.B) {
			events := make([]*event.Event, 1024)
			for i := range events {
				path := fmt.Sprintf("src/pkg/file%04d.go", i*tc.stride%len(events))
				events[i] = &event.Event{Seq: int64(i + 1), Tool: event.ToolWrite, WriteHashes: map[string]string{path: fp.Hash(path)}}
			}
			b.ReportAllocs()
			for b.Loop() {
				virtualWS(events)
			}
		})
	}
}

func TestVirtualWSMatchesFullFingerprint(t *testing.T) {
	edits := []*event.Event{
		{WriteHashes: map[string]string{"b": "1"}},
		{WriteHashes: map[string]string{"c": "2"}},
		{WriteHashes: map[string]string{"a": "3", "b": "4"}},
		{WriteHashes: map[string]string{"b": "4"}},
		{Tool: event.ToolShell, Mutating: true, Seq: 5},
		{Tool: event.ToolShell, Mutating: true, Seq: 6, WriteHashes: map[string]string{"d": "5"}},
		{WriteHashes: map[string]string{"a": "6"}, Deleted: []string{"a", "c", "missing"}},
		{Tool: event.ToolShell, Mutating: true, Seq: 8, Deleted: []string{"b", "d"}},
		{Tool: event.ToolRead},
		{WriteHashes: map[string]string{"c": "7"}},
		{Tool: event.ToolShell, Mutating: true, Seq: 11},
	}
	virtualWS(edits)
	states := []map[string]string{
		{}, {"b": "1"}, {"b": "1", "c": "2"}, {"a": "3", "b": "4", "c": "2"},
		{"a": "3", "b": "4", "c": "2"}, {"a": "3", "b": "4", "c": "2"},
		{"a": "3", "b": "4", "c": "2", "d": "5"}, {"b": "4", "d": "5"},
		{}, {}, {"c": "7"}, {"c": "7"},
	}
	var marks []string
	for i, files := range states {
		switch i {
		case 5, 8, 11:
			marks = append(marks, fmt.Sprintf("shell_mutation:%d", i))
		}
		want := fp.MapFP(files, marks)
		if i > 0 && edits[i-1].WSAfter != want {
			t.Fatalf("after edit %d: got %s, want %s", i, edits[i-1].WSAfter, want)
		}
		if i < len(edits) && edits[i].WSBefore != want {
			t.Fatalf("before edit %d: got %s, want %s", i+1, edits[i].WSBefore, want)
		}
	}
}
