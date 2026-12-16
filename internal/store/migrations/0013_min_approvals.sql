-- Several approvals per request (approvals.min_approvals, the four-eyes
-- principle). The number of approvals a request needs is the global setting
-- approvals.min_approvals (default 1, the old behaviour); no request carries
-- it, so nobody who creates a request can lower it.
--
-- approval_votes / submission_votes: one row per user and request. A vote of
-- decision 'approve' carries the binding hash of the decision the user
-- confirmed (code, parameters, targets, isolation, categories, backup); the
-- request is approved when enough different users approved with the same
-- hash. A deny ends the request at once and is recorded for the history.
-- user_id has no foreign key on purpose: deleted users stay as a row (0007)
-- and their votes stay too.
CREATE TABLE approval_votes (
    approval_id          TEXT NOT NULL REFERENCES approvals (id) ON DELETE CASCADE,
    user_id              TEXT NOT NULL,
    username             TEXT NOT NULL,
    decision             TEXT NOT NULL CHECK (decision IN ('approve', 'deny')),
    binding_hash         TEXT NOT NULL DEFAULT '',
    confirmed_categories TEXT NOT NULL DEFAULT '{}',
    backup_enabled       INTEGER NOT NULL DEFAULT 0,
    created_at           TEXT NOT NULL,
    PRIMARY KEY (approval_id, user_id)
);

CREATE TABLE submission_votes (
    version_id TEXT NOT NULL REFERENCES saved_action_versions (id) ON DELETE CASCADE,
    user_id    TEXT NOT NULL,
    username   TEXT NOT NULL,
    decision   TEXT NOT NULL CHECK (decision IN ('approve', 'deny')),
    created_at TEXT NOT NULL,
    PRIMARY KEY (version_id, user_id)
);
