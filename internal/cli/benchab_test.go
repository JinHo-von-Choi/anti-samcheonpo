package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/lang"
)

func TestBenchReportMarkdownShowsSelectedGate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trials.jsonl")
	if err := os.WriteFile(path, []byte("{\"arm\":\"off\",\"task\":\"fixture\",\"trial\":1}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		flag, threshold, criterion, column string
	}{
		{"--token-goal", "0.40", "40.0%", "토큰 기준 충족"},
		{"--cost-goal", "0.17", "17.0%", "비용 기준 충족"},
	} {
		cmd := benchReportCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs([]string{tc.flag, tc.threshold, path})
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		header, table, _ := strings.Cut(out.String(), "\n")
		if !strings.Contains(header, tc.criterion) || !strings.Contains(table, tc.column) {
			t.Fatalf("%s: %s", tc.flag, out.String())
		}
		if tc.flag == "--token-goal" && strings.Contains(header, lang.T("비용")) {
			t.Fatalf("token gate displayed as cost: %s", header)
		}
	}
}
