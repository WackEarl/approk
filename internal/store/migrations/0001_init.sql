-- Initial schema. All times are UTC RFC 3339 strings.
CREATE TABLE users (
    id            TEXT PRIMARY KEY,
    username      TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    role          TEXT NOT NULL CHECK (role IN ('admin', 'approver', 'viewer')),
    disabled      INTEGER NOT NULL DEFAULT 0,
    created_at    TEXT NOT NULL
);

CREATE TABLE sessions (
    token_hash TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    csrf       TEXT NOT NULL,
    created_at TEXT NOT NULL,
    expires_at TEXT NOT NULL
);

CREATE TABLE clients (
    id           TEXT PRIMARY KEY,
    name         TEXT NOT NULL UNIQUE,
    token_prefix TEXT NOT NULL UNIQUE,
    token_hash   TEXT NOT NULL,
    permissions  TEXT NOT NULL,
    created_at   TEXT NOT NULL,
    last_used_at TEXT NOT NULL DEFAULT '',
    revoked_at   TEXT NOT NULL DEFAULT ''
);

CREATE TABLE runs (
    id                 TEXT PRIMARY KEY,
    action_id          TEXT NOT NULL,
    kind               TEXT NOT NULL,
    action_version     TEXT NOT NULL,
    title              TEXT NOT NULL,
    category           TEXT NOT NULL,
    client_id          TEXT NOT NULL DEFAULT '',
    user_id            TEXT NOT NULL DEFAULT '',
    params             TEXT NOT NULL,          -- masked values (JSON)
    params_sealed      TEXT NOT NULL DEFAULT '', -- encrypted secret values
    params_hash        TEXT NOT NULL,
    reason             TEXT NOT NULL DEFAULT '',
    ticket             TEXT NOT NULL DEFAULT '',
    state              TEXT NOT NULL,
    message            TEXT NOT NULL DEFAULT '',
    dry_run_state      TEXT NOT NULL DEFAULT '',
    dry_run_result     TEXT NOT NULL DEFAULT '',
    code_hash          TEXT NOT NULL,
    binding_hash       TEXT NOT NULL DEFAULT '',
    backup_enabled     INTEGER NOT NULL DEFAULT 0,
    warnings           TEXT NOT NULL DEFAULT '[]',
    archive_path       TEXT NOT NULL,
    created_at         TEXT NOT NULL,
    started_at         TEXT NOT NULL DEFAULT '',
    finished_at        TEXT NOT NULL DEFAULT '',
    workdir_cleanup_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX runs_state ON runs (state);
CREATE INDEX runs_action_client ON runs (action_id, client_id, created_at);

CREATE TABLE run_parts (
    run_id        TEXT NOT NULL REFERENCES runs (id) ON DELETE CASCADE,
    idx           INTEGER NOT NULL,
    part_id       TEXT NOT NULL,
    category      TEXT NOT NULL,
    executor      TEXT NOT NULL,
    state         TEXT NOT NULL,
    exit_code     INTEGER,
    test_passed   INTEGER,
    test_attempts INTEGER NOT NULL DEFAULT 0,
    reverted      INTEGER NOT NULL DEFAULT 0,
    message       TEXT NOT NULL DEFAULT '',
    started_at    TEXT NOT NULL DEFAULT '',
    finished_at   TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (run_id, idx)
);

CREATE TABLE approvals (
    id                   TEXT PRIMARY KEY,
    run_id               TEXT NOT NULL UNIQUE REFERENCES runs (id) ON DELETE CASCADE,
    state                TEXT NOT NULL,
    binding_hash         TEXT NOT NULL DEFAULT '',
    confirmed_categories TEXT NOT NULL DEFAULT '{}',
    backup_enabled       INTEGER NOT NULL DEFAULT 0,
    double_confirmed_at  TEXT NOT NULL DEFAULT '',
    decided_by           TEXT NOT NULL DEFAULT '',
    decided_at           TEXT NOT NULL DEFAULT '',
    deny_reason          TEXT NOT NULL DEFAULT '',
    expires_at           TEXT NOT NULL,
    created_at           TEXT NOT NULL
);
CREATE INDEX approvals_state ON approvals (state, expires_at);

CREATE TABLE locks (
    target      TEXT PRIMARY KEY,
    run_id      TEXT NOT NULL,
    acquired_at TEXT NOT NULL
);
CREATE INDEX locks_run ON locks (run_id);

-- Append-only audit log.
CREATE TABLE audit (
    id        INTEGER PRIMARY KEY AUTOINCREMENT,
    at        TEXT NOT NULL,
    actor     TEXT NOT NULL,
    event     TEXT NOT NULL,
    run_id    TEXT NOT NULL DEFAULT '',
    action_id TEXT NOT NULL DEFAULT '',
    details   TEXT NOT NULL DEFAULT ''
);
CREATE INDEX audit_at ON audit (at);
