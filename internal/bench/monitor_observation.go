package bench

import "github.com/JinHo-von-Choi/anti-samcheonpo/internal/ledger"

type observedMonitorActions struct {
	TargetDeliveries *int `json:"target_deliveries,omitempty"`
	PrintedStopHolds int  `json:"printed_stop_holds"`
	UserReproaches   int  `json:"user_reproaches"`
}

// An empty daemon ledger is not evidence that a trial was monitored. Read the
// agent's exact session after shutdown, independently of monitor token cost.
func monitorObservation(path, session, target string) (events, delivered int, actions *observedMonitorActions, problem string) {
	db, err := ledger.OpenReadOnly(path)
	if err != nil {
		return 0, 0, nil, err.Error()
	}
	defer db.Close()
	if err = db.QueryRow(`SELECT COUNT(*) FROM event WHERE session_id=?`, session).Scan(&events); err != nil {
		return 0, 0, nil, err.Error()
	}
	if events == 0 {
		return 0, 0, nil, "monitor received no events for the agent session"
	}
	actions = &observedMonitorActions{}
	err = db.QueryRow(`SELECT COUNT(*),
			COUNT(DISTINCT CASE WHEN blocked=1 AND json_extract(metadata,'$.phase')='stop' THEN verdict_id END),
			(SELECT COUNT(*) FROM reproach WHERE session_id=? AND basis='live')
		FROM intervention WHERE session_id=? AND delivery_state='delivered'`, session, session).
		Scan(&delivered, &actions.PrintedStopHolds, &actions.UserReproaches)
	if err != nil {
		return events, 0, nil, err.Error()
	}
	if target != "" {
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM intervention WHERE session_id=? AND rule=? AND delivery_state='delivered'`, session, target).Scan(&count); err != nil {
			return events, delivered, nil, err.Error()
		}
		actions.TargetDeliveries = &count
	}
	return events, delivered, actions, ""
}
