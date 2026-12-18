-- A reservation outlives the hook and the process. Unresolved rows are
-- deliberately exclusive even when the command that launched a job exits.
CREATE TABLE effect_decision (
    id TEXT PRIMARY KEY,
    project_key TEXT NOT NULL,
    session_key TEXT NOT NULL,
    task_key TEXT NOT NULL,
    action_key TEXT NOT NULL,
    kind TEXT NOT NULL,
    state TEXT NOT NULL,
    decided_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE INDEX effect_project ON effect_decision(project_key, state);
CREATE TABLE effect_resource (
    resource_key TEXT PRIMARY KEY,
    decision_id TEXT NOT NULL REFERENCES effect_decision(id)
);
CREATE INDEX effect_owner ON effect_resource(decision_id);

CREATE TABLE effect_refusal (
    project_key TEXT NOT NULL,
    task_key TEXT NOT NULL,
    kind TEXT NOT NULL,
    resource_key TEXT NOT NULL,
    decision_id TEXT NOT NULL REFERENCES effect_decision(id),
    PRIMARY KEY(project_key, task_key, kind, resource_key)
);
CREATE INDEX effect_refusal_owner ON effect_refusal(decision_id);
