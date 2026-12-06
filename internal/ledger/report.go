package ledger

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/JinHo-von-Choi/anti-samcheonpo/internal/analyze"
)

type ledgerQuery interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type bucketData struct {
	totals       analyze.Totals
	lastActivity string
	eventCount   int
}

// BucketTotals rebuilds the totals of the requested sessions.
func (d *DB) BucketTotals(ids []string) (map[string]analyze.Totals, error) {
	data, err := readBuckets(context.Background(), d, ids, true)
	if err != nil {
		return nil, err
	}
	out := make(map[string]analyze.Totals, len(data))
	for id, b := range data {
		out[id] = b.totals
	}
	return out, nil
}

func readBuckets(ctx context.Context, q ledgerQuery, ids []string, includeVerdicts bool) (map[string]*bucketData, error) {
	out := make(map[string]*bucketData, len(ids))
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		if _, exists := out[id]; exists {
			continue
		}
		args = append(args, id)
		out[id] = &bucketData{totals: analyze.Totals{
			BucketMicro: map[string]int64{}, BucketTokens: map[string]int64{},
			SymptomMicro: map[string]int64{}, SymptomTokens: map[string]int64{},
			SymptomCount: map[string]int{}, Interventions: map[string]int{},
		}}
	}
	for batch := range slices.Chunk(args, 400) {
		in := "(" + strings.Repeat("?,", len(batch)-1) + "?)"
		err := readReportRows(ctx, q, `SELECT session_id, COALESCE(bucket,''), COALESCE(symptom,''), estimated, priced,
			COALESCE(SUM(cost_micro_krw),0), COALESCE(SUM(tokens_in+tokens_out+tokens_cache_read+tokens_cache_write),0),
			COUNT(*), COALESCE(MAX(ts),'') FROM event WHERE session_id IN `+in+
			` GROUP BY session_id,bucket,symptom,estimated,priced`, batch, func(row *sql.Rows) error {
			var id, bucket, symptom, last string
			var estimated, priced, n int
			var micro, tokens int64
			if err := row.Scan(&id, &bucket, &symptom, &estimated, &priced, &micro, &tokens, &n, &last); err != nil {
				return err
			}
			b := out[id]
			b.eventCount += n
			b.lastActivity = max(b.lastActivity, last)
			t := &b.totals
			t.Micro += micro
			t.Tokens += tokens
			if priced == 0 {
				t.UnpricedTokens += tokens
			}
			t.BucketMicro[bucket] += micro
			t.BucketTokens[bucket] += tokens
			if bucket == analyze.BucketWaste {
				t.SymptomMicro[symptom] += micro
				t.SymptomTokens[symptom] += tokens
				t.SymptomCount[symptom] += n
			}
			if estimated == 1 {
				t.EstimatedMicro += micro
				t.EstimatedTokens += tokens
			}
			return nil
		})
		if err != nil {
			return out, err
		}
		if !includeVerdicts {
			continue
		}
		err = readReportRows(ctx, q, `SELECT session_id,level,COUNT(*) FROM verdict WHERE is_primary=1 AND level>0 AND session_id IN `+in+` GROUP BY session_id,level`,
			batch, func(row *sql.Rows) error {
				var id string
				var level, n int
				if err := row.Scan(&id, &level, &n); err != nil {
					return err
				}
				out[id].totals.Interventions[fmt.Sprintf("L%d", level)] += n
				return nil
			})
		if err != nil {
			return out, err
		}
		err = readReportRows(ctx, q, `SELECT id,COALESCE(started_at,''),COALESCE(ended_at,'') FROM session WHERE id IN `+in,
			batch, func(row *sql.Rows) error {
				var id, started, ended string
				if err := row.Scan(&id, &started, &ended); err != nil {
					return err
				}
				a, _ := time.Parse(time.RFC3339Nano, started)
				b, _ := time.Parse(time.RFC3339Nano, ended)
				if !a.IsZero() && b.After(a) {
					out[id].totals.Minutes = int(b.Sub(a).Minutes())
				}
				return nil
			})
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

func readReportRows(ctx context.Context, q ledgerQuery, sqlText string, args []any, consume func(*sql.Rows) error) error {
	rows, err := q.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := consume(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

type ReportSession struct {
	ID, Agent, Mode, Source, CloseReason, Evaluator string
	Analyzed, Activity                              time.Time
	HasChecks, DetailMissing                        bool
	Totals                                          analyze.Totals
}

// ReportSessions reads observation metadata and bucket totals from one snapshot.
func (d *DB) ReportSessions(ctx context.Context, since time.Time, agent, mode string) ([]ReportSession, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	filter := "(s.started_at IS NULL OR s.started_at >= ?)"
	args := []any{since.UTC().Format(time.RFC3339Nano)}
	if agent != "" && agent != "all" {
		filter += " AND s.agent=?"
		args = append(args, agent)
	}
	if mode != "" && mode != "all" {
		filter += " AND s.mode=?"
		args = append(args, mode)
	}
	var out []ReportSession
	var ids []string
	err = readReportRows(ctx, tx, `WITH selected AS MATERIALIZED (SELECT s.* FROM session s WHERE `+filter+`),
		checks AS (SELECT p.session_id FROM progress p WHERE p.session_id IN (SELECT id FROM selected) GROUP BY p.session_id)
		SELECT s.id,s.agent,s.mode,COALESCE(s.source_path,''),
		       COALESCE(o.close_reason,'legacy_unknown'),COALESCE(o.evaluator_version,json_extract(sl.seal,'$.evaluator'),''),
		       COALESCE(s.analyzed_at,''),COALESCE(o.last_activity_at,''),p.session_id IS NOT NULL,
		       s.total_micro_krw,s.total_tokens,s.unpriced_tokens
		FROM selected s
		LEFT JOIN session_observation o ON o.session_id=s.id
		LEFT JOIN session_seal sl ON sl.session_id=s.id
		LEFT JOIN checks p ON p.session_id=s.id`, args, func(row *sql.Rows) error {
		var s ReportSession
		var analyzed, activity string
		if err := row.Scan(&s.ID, &s.Agent, &s.Mode, &s.Source, &s.CloseReason, &s.Evaluator,
			&analyzed, &activity, &s.HasChecks, &s.Totals.Micro, &s.Totals.Tokens, &s.Totals.UnpricedTokens); err != nil {
			return err
		}
		s.Analyzed, _ = time.Parse(time.RFC3339Nano, analyzed)
		s.Activity, _ = time.Parse(time.RFC3339Nano, activity)
		out = append(out, s)
		ids = append(ids, s.ID)
		return nil
	})
	if err != nil {
		return nil, err
	}
	buckets, err := readBuckets(ctx, tx, ids, false)
	if err != nil {
		return nil, err
	}
	for i := range out {
		r := &out[i]
		b := buckets[r.ID]
		if b.eventCount == 0 {
			r.DetailMissing = true
			continue
		}
		r.Totals = b.totals
		if activity, err := time.Parse(time.RFC3339Nano, b.lastActivity); err == nil {
			r.Activity = activity
		}
	}
	return out, tx.Commit()
}
