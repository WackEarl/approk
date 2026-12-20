-- Review of a run by a second API client (a bot) before a person decides. A
-- review is only a hint: it never approves or blocks a run. It is bound to
-- the code and the parameters that the reviewer was asked about
-- (code_hash, params_hash of the run when the review was requested): a review
-- whose hashes differ from the run's is shown as invalid and is not counted.
-- state is "requested" (no answer yet), "ok" or "failed"; a failed review has
-- a comment. There is at most one review per run and reviewer.
CREATE TABLE run_reviews (
    id                 TEXT PRIMARY KEY,
    run_id             TEXT NOT NULL REFERENCES runs (id),
    reviewer_client_id TEXT NOT NULL REFERENCES clients (id),
    state              TEXT NOT NULL CHECK (state IN ('requested', 'ok', 'failed')),
    comment            TEXT NOT NULL DEFAULT '',
    code_hash          TEXT NOT NULL,
    params_hash        TEXT NOT NULL,
    requested_by       TEXT NOT NULL,   -- actor: user:<name> or system
    requested_at       TEXT NOT NULL,
    decided_at         TEXT NOT NULL DEFAULT '',
    UNIQUE (run_id, reviewer_client_id)
);
CREATE INDEX run_reviews_client ON run_reviews (reviewer_client_id, state);
