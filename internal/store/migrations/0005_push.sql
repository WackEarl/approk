-- Web Push: one subscription per browser profile (device) and user, and the
-- per-user choice of which events notify.
CREATE TABLE push_subscriptions (
    id              TEXT PRIMARY KEY,
    user_id         TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    endpoint        TEXT NOT NULL UNIQUE,
    p256dh          TEXT NOT NULL,
    auth            TEXT NOT NULL,
    label           TEXT NOT NULL DEFAULT '',
    created_at      TEXT NOT NULL,
    last_success_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX push_subscriptions_user ON push_subscriptions (user_id);

CREATE TABLE push_prefs (
    user_id   TEXT PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    on_halted INTEGER NOT NULL DEFAULT 0,
    on_failed INTEGER NOT NULL DEFAULT 0
);
