package ledger

import (
	"errors"
	"time"
)

// EffectDecision stores only opaque identifiers and controlled categories.
type EffectDecision struct {
	ID, Project, Session, Task, Action, Kind, State string
}

func (d *DB) DecideEffect(e EffectDecision, keys []string) error {
	if len(keys) == 0 || e.State != "reserved" && e.State != "rejected" {
		return errors.New("invalid effect decision")
	}
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	_, err = tx.Exec("INSERT INTO effect_decision VALUES (?,?,?,?,?,?,?,?,?)", e.ID, e.Project, e.Session, e.Task, e.Action, e.Kind, e.State, now, now)
	if err != nil {
		return err
	}
	for _, key := range keys {
		if e.State == "rejected" {
			if _, err := tx.Exec("INSERT OR REPLACE INTO effect_refusal VALUES (?,?,?,?,?)", e.Project, e.Task, e.Kind, key, e.ID); err != nil {
				return err
			}
		} else {
			var denied bool
			if err := tx.QueryRow("SELECT EXISTS (SELECT 1 FROM effect_refusal f JOIN effect_decision d ON f.decision_id=d.id WHERE f.project_key=? AND f.task_key=? AND f.kind=? AND f.resource_key=? AND d.state<>'reconsidered')", e.Project, e.Task, e.Kind, key).Scan(&denied); err != nil {
				return err
			}
			if denied {
				return errors.New("action previously rejected for this task")
			}
			r, err := tx.Exec("INSERT INTO effect_resource VALUES (?,?) ON CONFLICT(resource_key) DO NOTHING", key, e.ID)
			if err != nil {
				return err
			}
			if n, _ := r.RowsAffected(); n != 1 {
				return errors.New("resource already reserved or awaiting verification")
			}
		}
	}
	return tx.Commit()
}

// A late report can never release the next owner's reservation.
func (d *DB) FinishEffect(project, id, state string) error {
	switch state {
	case "returned", "settled", "withdrawn":
	default:
		return errors.New("invalid effect result")
	}
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	r, err := tx.Exec("UPDATE effect_decision SET state=?,updated_at=? WHERE id=? AND project_key=? AND state='reserved'", state, time.Now().Unix(), id, project)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n != 1 {
		return errors.New("no matching reservation")
	}
	if state == "withdrawn" {
		_, err = tx.Exec("INSERT OR REPLACE INTO effect_refusal SELECT d.project_key,d.task_key,d.kind,r.resource_key,d.id FROM effect_decision d JOIN effect_resource r ON d.id=r.decision_id WHERE d.id=?", id)
		if err != nil {
			return err
		}
	}
	if _, err = tx.Exec("DELETE FROM effect_resource WHERE decision_id=?", id); err != nil {
		return err
	}
	return tx.Commit()
}

// Refusals follow the task across sessions. Reconsidering never grants a call.
func (d *DB) Refusals(project, task string) (map[string]string, error) {
	rows, err := d.Query("SELECT f.kind,f.resource_key,f.decision_id FROM effect_refusal f JOIN effect_decision d ON d.id=f.decision_id WHERE f.project_key=? AND f.task_key=? AND d.state<>'reconsidered'", project, task)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var kind, key, id string
		if err := rows.Scan(&kind, &key, &id); err != nil {
			return nil, err
		}
		out[kind+":"+key] = id
	}
	return out, rows.Err()
}

func (d *DB) ReconsiderEffect(project, task, id string) error {
	r, err := d.Exec("UPDATE effect_decision SET state='reconsidered',updated_at=? WHERE project_key=? AND task_key=? AND id=? AND state IN ('rejected','withdrawn')", time.Now().Unix(), project, task, id)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return errors.New("no matching refusal")
	}
	return nil
}

func (d *DB) OpenEffects(project string) ([]EffectDecision, error) {
	rows, err := d.Query("SELECT id,session_key,task_key,action_key,kind,state FROM effect_decision WHERE project_key=? AND state='reserved' ORDER BY decided_at,id", project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EffectDecision
	for rows.Next() {
		var e EffectDecision
		e.Project = project
		if err := rows.Scan(&e.ID, &e.Session, &e.Task, &e.Action, &e.Kind, &e.State); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
