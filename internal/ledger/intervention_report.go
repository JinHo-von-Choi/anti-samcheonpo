package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/recovery"
)

type InterventionReportRow struct {
	Agent               string         `json:"agent"`
	Rule                string         `json:"rule"`
	Arm                 string         `json:"arm,omitempty"`
	Verdicts            int            `json:"verdicts"`
	RecordedBlocks      int            `json:"recorded_blocks"`
	EmittedVerdicts     int            `json:"emitted_verdicts"`
	PrintedVerdicts     int            `json:"printed_verdicts"`
	ToolDenials         int            `json:"printed_tool_denials"`
	StopHolds           int            `json:"printed_stop_holds"`
	UnknownBlocks       int            `json:"printed_blocks_unknown_phase"`
	UnknownHostReceipts int            `json:"host_receipt_unknown"`
	Attempts            int            `json:"recovery_attempts"`
	ObservedAttempts    int            `json:"observed_attempts"`
	CensoredAttempts    int            `json:"censored_attempts"`
	RecoveryReasons     map[string]int `json:"recovery_reasons"`
	DecisionReasons     map[string]int `json:"decision_reasons"`
}

type InterventionReport struct {
	Since            time.Time               `json:"since"`
	Mode             string                  `json:"mode"`
	VerdictTimeBasis string                  `json:"verdict_time_basis"`
	OutputTimeBasis  string                  `json:"output_time_basis"`
	AttemptTimeBasis string                  `json:"attempt_time_basis"`
	Rows             []InterventionReportRow `json:"rows"`
}

// InterventionSummary keeps verdict, output and recovery attempt denominators
// independent. An output receipt confirms printing at the client.
func (d *DB) InterventionSummary(ctx context.Context, since time.Time, agent, mode string, byArm bool) (InterventionReport, error) {
	out := InterventionReport{
		Since: since, Mode: mode, VerdictTimeBasis: "session_started_at",
		OutputTimeBasis: "emitted_at_or_printed_at", AttemptTimeBasis: "created_at",
		Rows: []InterventionReportRow{},
	}
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	type group struct{ agent, rule, arm string }
	rows := make(map[group]*InterventionReportRow)
	get := func(a, rule, arm string) *InterventionReportRow {
		if !byArm {
			arm = ""
		}
		key := group{a, rule, arm}
		if rows[key] == nil {
			rows[key] = &InterventionReportRow{Agent: a, Rule: rule, Arm: arm, RecoveryReasons: map[string]int{}, DecisionReasons: map[string]int{}}
		}
		return rows[key]
	}
	filter := " WHERE 1=1"
	var filterArgs []any
	if agent != "" && agent != "all" {
		filter += " AND s.agent=?"
		filterArgs = append(filterArgs, agent)
	}
	if mode != "" && mode != "all" {
		filter += " AND s.mode=?"
		filterArgs = append(filterArgs, mode)
	}
	floor := strings.TrimSuffix(since.UTC().Truncate(time.Second).Format(time.RFC3339), "Z")
	atOrAfter := strings.TrimSuffix(since.UTC().Format(time.RFC3339Nano), "Z")
	sessionTime := " AND s.started_at>=? AND rtrim(s.started_at,'Z')>=?"
	sessionArgs := append(slices.Clone(filterArgs), floor, atOrAfter)
	err = readReportRows(ctx, tx, `SELECT s.agent,v.rule,COALESCE(v.arm,''),COUNT(*) FROM session s
		CROSS JOIN verdict v ON v.session_id=s.id`+filter+sessionTime+` GROUP BY 1,2,3`, sessionArgs, func(row *sql.Rows) error {
		var a, rule, arm string
		var count int
		if err := row.Scan(&a, &rule, &arm, &count); err != nil {
			return err
		}
		get(a, rule, arm).Verdicts += count
		return nil
	})
	if err != nil {
		return out, err
	}
	err = readReportRows(ctx, tx, `SELECT a,rule,arm,code,COUNT(*) FROM (
		SELECT DISTINCT s.agent AS a,json_extract(j.value,'$.rule') AS rule,
		       COALESCE(v.arm,'') AS arm,eo.session_id,eo.seq,json_extract(j.value,'$.code') AS code
		FROM session s CROSS JOIN event_observation eo ON eo.session_id=s.id
		CROSS JOIN json_each(CASE WHEN instr(eo.payload,'"decisions"')>0 THEN eo.payload ELSE '{}' END,'$.decisions') j
		LEFT JOIN verdict v ON v.session_id=s.id AND v.seq=eo.seq AND v.rule=json_extract(j.value,'$.rule')
		`+filter+sessionTime+` AND COALESCE(json_extract(j.value,'$.rule'),'')<>''
		AND COALESCE(json_extract(j.value,'$.code'),'')<>''
	) GROUP BY 1,2,3,4`, sessionArgs, func(row *sql.Rows) error {
		var a, rule, arm, code string
		var count int
		if err := row.Scan(&a, &rule, &arm, &code, &count); err != nil {
			return err
		}
		get(a, rule, arm).DecisionReasons[code] += count
		return nil
	})
	if err != nil {
		return out, err
	}
	err = readReportRows(ctx, tx, `SELECT a,rule,arm,COUNT(*) FROM (
		SELECT DISTINCT s.agent AS a,COALESCE(NULLIF(i.rule,''),v.rule,'') AS rule,COALESCE(i.arm,'') AS arm,i.session_id,i.verdict_id
		FROM intervention i LEFT JOIN session s ON s.id=i.session_id
		LEFT JOIN verdict v ON v.session_id=i.session_id AND v.id=i.verdict_id`+filter+sessionTime+
		` AND i.blocked=1) GROUP BY 1,2,3`, sessionArgs, func(row *sql.Rows) error {
		var a, rule, arm string
		var count int
		if err := row.Scan(&a, &rule, &arm, &count); err != nil {
			return err
		}
		get(a, rule, arm).RecordedBlocks += count
		return nil
	})
	if err != nil {
		return out, err
	}
	outArgs := append(slices.Clone(filterArgs), floor, floor)
	type outputKey struct{ session, verdict string }
	type outputFlags struct{ emitted, printed, deny, hold, unknown bool }
	outputs := make(map[outputKey]outputFlags)
	err = readReportRows(ctx, tx, `SELECT i.session_id,i.verdict_id,COALESCE(s.agent,''),COALESCE(NULLIF(i.rule,''),v.rule,''),
		COALESCE(i.arm,''),COALESCE(i.emitted_at,''),COALESCE(i.delivered_at,''),COALESCE(i.blocked,0),
		COALESCE(json_extract(CASE WHEN json_valid(i.metadata) THEN i.metadata ELSE '{}' END,'$.phase'),'')
		FROM intervention i LEFT JOIN session s ON s.id=i.session_id
		LEFT JOIN verdict v ON v.session_id=i.session_id AND v.id=i.verdict_id`+filter+
		` AND (i.emitted_at>=? OR i.delivered_at>=?)`, outArgs, func(row *sql.Rows) error {
		var key outputKey
		var a, rule, arm, emitted, printed, phase string
		var blocked bool
		if err := row.Scan(&key.session, &key.verdict, &a, &rule, &arm, &emitted, &printed, &blocked, &phase); err != nil {
			return err
		}
		flags := outputs[key]
		r := get(a, rule, arm)
		if !flags.emitted && reportTimeInWindow(emitted, since) {
			flags.emitted = true
			r.EmittedVerdicts++
		}
		if reportTimeInWindow(printed, since) {
			if !flags.printed {
				flags.printed = true
				r.PrintedVerdicts++
				r.UnknownHostReceipts++
			}
			if blocked {
				switch phase {
				case "before_tool":
					if !flags.deny {
						flags.deny = true
						r.ToolDenials++
					}
				case "stop":
					if !flags.hold {
						flags.hold = true
						r.StopHolds++
					}
				default:
					if !flags.unknown {
						flags.unknown = true
						r.UnknownBlocks++
					}
				}
			}
		}
		outputs[key] = flags
		return nil
	})
	if err != nil {
		return out, err
	}
	attemptFilter, attemptArgs := filter, slices.Clone(filterArgs)
	if agent != "" && agent != "all" {
		attemptFilter += " AND a.agent=?"
		attemptArgs = append(attemptArgs, agent)
	}
	err = readReportRows(ctx, tx, `SELECT a.payload FROM recovery_attempt a LEFT JOIN session s ON s.id=a.session_id`+attemptFilter,
		attemptArgs, func(row *sql.Rows) error {
			var raw []byte
			if err := row.Scan(&raw); err != nil {
				return err
			}
			var a recovery.Attempt
			if err := json.Unmarshal(raw, &a); err != nil {
				return err
			}
			if a.CreatedAt.Before(since) {
				return nil
			}
			r := get(a.Agent, a.Rule, a.Arm)
			r.Attempts++
			switch a.Stage {
			case recovery.EffectObserved:
				r.ObservedAttempts++
			case recovery.Censored:
				r.CensoredAttempts++
			}
			if a.Observation != "" {
				r.RecoveryReasons[a.Observation]++
			}
			return nil
		})
	if err != nil {
		return out, err
	}
	for _, row := range rows {
		out.Rows = append(out.Rows, *row)
	}
	slices.SortFunc(out.Rows, func(a, b InterventionReportRow) int {
		return strings.Compare(a.Agent+"\x00"+a.Rule+"\x00"+a.Arm, b.Agent+"\x00"+b.Rule+"\x00"+b.Arm)
	})
	return out, tx.Commit()
}

func reportTimeInWindow(raw string, since time.Time) bool {
	at, err := time.Parse(time.RFC3339Nano, raw)
	return err == nil && !at.Before(since)
}
