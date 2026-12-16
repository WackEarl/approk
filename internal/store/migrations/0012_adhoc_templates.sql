-- Ad-hoc scripts as templates (hints for the approver, never part of an
-- approval).
--
-- run_fingerprints: one row per ad-hoc run that a person approved. simhash is
-- the SimHash (16 hexadecimal digits) of the normalised lines of the run's
-- code; requester, executors and languages are the keys that candidates must
-- share before the hashes are compared. code_hash is the exact hash of the
-- run, kept so a diff can check the archive against it. Rows older than the
-- archive retention are deleted.
CREATE TABLE run_fingerprints (
    run_id      TEXT PRIMARY KEY REFERENCES runs (id) ON DELETE CASCADE,
    requester   TEXT NOT NULL,   -- client:<id> or user:<id>
    executors   TEXT NOT NULL,
    languages   TEXT NOT NULL,
    simhash     TEXT NOT NULL,
    code_hash   TEXT NOT NULL,
    approved_at TEXT NOT NULL
);
CREATE INDEX run_fingerprints_group ON run_fingerprints (requester, executors, languages, approved_at);

-- saved_version_origins: a storage review (saved_action_versions) that a
-- person created from an approved ad-hoc run ("Save as template"). It only
-- records where the definition came from; the review itself is unchanged.
CREATE TABLE saved_version_origins (
    version_id TEXT PRIMARY KEY REFERENCES saved_action_versions (id),
    run_id     TEXT NOT NULL REFERENCES runs (id) ON DELETE CASCADE,
    created_by TEXT NOT NULL,   -- actor: user:<name>
    created_at TEXT NOT NULL
);
