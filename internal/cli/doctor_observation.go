package cli

import (
	"fmt"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/lang"
	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/ledger"
)

func hostObservationCheck(dbPath, agent string) diagnostic {
	id := agent + "_observation"
	db, err := ledger.OpenReadOnly(dbPath)
	if err != nil {
		return diagnostic{id, "warning", lang.T("최근 실시간 세션의 사용량·종료 관측을 확인할 수 없음")}
	}
	defer db.Close()
	rows, err := db.Query(`SELECT COALESCE(o.close_reason,'legacy_unknown'),COUNT(*),SUM(s.total_tokens>0)
		FROM session s LEFT JOIN session_observation o ON o.session_id=s.id
		WHERE s.mode='live' AND s.agent=? AND s.started_at>=? GROUP BY 1`,
		agent, time.Now().AddDate(0, 0, -30).UTC().Format(time.RFC3339Nano))
	if err != nil {
		return diagnostic{id, "warning", lang.T("최근 실시간 세션의 사용량·종료 관측을 확인할 수 없음")}
	}
	defer rows.Close()
	var total, usage, end, open, idle, host, daemon, unknown int
	for rows.Next() {
		var reason string
		var n, observed int
		if err = rows.Scan(&reason, &n, &observed); err != nil {
			break
		}
		total += n
		usage += observed
		switch reason {
		case ledger.ObservationSessionEnd:
			end += n
		case ledger.ObservationOpen:
			open += n
		case ledger.ObservationIdleTimeout:
			idle += n
		case ledger.ObservationHostExited:
			host += n
		case ledger.ObservationDaemonLost, ledger.ObservationDaemonShutdown:
			daemon += n
		default:
			unknown += n
		}
	}
	if err != nil || rows.Err() != nil || total == 0 {
		return diagnostic{id, "warning", lang.T("최근 30일 실시간 사용량·종료 관측 미확인")}
	}
	status := "ok"
	if usage < total || end < total {
		status = "warning"
	}
	return diagnostic{id, status, fmt.Sprintf(lang.T("최근 30일 실시간 %d건 · 토큰 기록 %d건 · 세션 종료 훅 %d건 · 관측 중 %d건 · 무활동 %d건 · 프로세스 종료 %d건 · 데몬 관측 중단 %d건 · 종료 미상 %d건"),
		total, usage, end, open, idle, host, daemon, unknown)}
}
