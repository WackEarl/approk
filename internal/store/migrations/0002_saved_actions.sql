-- Saved actions: fixed actions submitted by clients and stored after a
-- human review. Every version is kept.
CREATE TABLE saved_actions (
    id                TEXT PRIMARY KEY,
    state             TEXT NOT NULL CHECK (state IN ('active', 'disabled', 'deleted')),
    active_version_no INTEGER NOT NULL,
    created_at        TEXT NOT NULL,
    updated_at        TEXT NOT NULL
);

CREATE TABLE saved_action_versions (
    id           TEXT PRIMARY KEY, -- submission id
    action_id    TEXT NOT NULL,
    version_no   INTEGER NOT NULL,
    state        TEXT NOT NULL CHECK (state IN ('pending', 'active', 'superseded', 'denied', 'expired')),
    definition   TEXT NOT NULL,    -- canonical JSON of the validated action
    code_hash    TEXT NOT NULL,
    version      TEXT NOT NULL,
    warnings     TEXT NOT NULL DEFAULT '[]',
    client_id    TEXT NOT NULL,
    submitted_at TEXT NOT NULL,
    expires_at   TEXT NOT NULL,
    decided_by   TEXT NOT NULL DEFAULT '',
    decided_at   TEXT NOT NULL DEFAULT '',
    deny_reason  TEXT NOT NULL DEFAULT '',
    UNIQUE (action_id, version_no)
);
CREATE INDEX saved_versions_state ON saved_action_versions (state, expires_at);
