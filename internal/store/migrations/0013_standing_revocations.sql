-- Standing approval (approval: none) that an approver or admin ended before
-- its time (approval_until) or without one. Keyed by action and by the
-- version (hash of the definition) that was revoked: a changed definition (a
-- new version of a saved action, an edited YAML file, a new approval_until)
-- is a new standing approval that nobody revoked, so the revocation does not
-- apply to it. The row of the old version stays: if the definition comes back
-- (A, B, A) the old revocation holds again. "Restore" deletes the row of the
-- current version.
CREATE TABLE standing_revocations (
    action_id  TEXT NOT NULL,
    version    TEXT NOT NULL,
    revoked_by TEXT NOT NULL,   -- actor: user:<name>
    revoked_at TEXT NOT NULL,
    PRIMARY KEY (action_id, version)
);
