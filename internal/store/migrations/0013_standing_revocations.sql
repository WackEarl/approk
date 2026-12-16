-- Standing approval (approval: none) that an approver or admin ended before
-- its time (approval_until) or without one. Keyed by action and by the
-- version (hash of the definition) that was revoked: a changed definition (a
-- new version of a saved action, an edited YAML file, a new approval_until)
-- is a new standing approval that nobody revoked, so the revocation lapses by
-- itself. "Restore" deletes the row.
CREATE TABLE standing_revocations (
    action_id  TEXT PRIMARY KEY,
    version    TEXT NOT NULL,
    revoked_by TEXT NOT NULL,   -- actor: user:<name>
    revoked_at TEXT NOT NULL
);
