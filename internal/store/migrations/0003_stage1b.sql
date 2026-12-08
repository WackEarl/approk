-- Stage 1b: TOTP, recovery codes, client callbacks and shared documents.
ALTER TABLE users ADD COLUMN totp_secret TEXT NOT NULL DEFAULT '';   -- sealed
ALTER TABLE users ADD COLUMN totp_enabled INTEGER NOT NULL DEFAULT 0;
ALTER TABLE users ADD COLUMN totp_last_step INTEGER NOT NULL DEFAULT 0;

CREATE TABLE recovery_codes (
    user_id   TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    code_hash TEXT NOT NULL,
    used_at   TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (user_id, code_hash)
);

ALTER TABLE clients ADD COLUMN callback_url TEXT NOT NULL DEFAULT '';
ALTER TABLE clients ADD COLUMN callback_secret TEXT NOT NULL DEFAULT ''; -- sealed

CREATE TABLE documents (
    id         TEXT PRIMARY KEY,
    client_id  TEXT NOT NULL,
    title      TEXT NOT NULL,
    format     TEXT NOT NULL CHECK (format IN ('markdown', 'text', 'image')),
    mime       TEXT NOT NULL DEFAULT '',
    size       INTEGER NOT NULL,
    files      TEXT NOT NULL DEFAULT '[]', -- attachments (JSON)
    path       TEXT NOT NULL,
    created_at TEXT NOT NULL
);
CREATE INDEX documents_created ON documents (created_at);
