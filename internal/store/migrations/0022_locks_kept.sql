-- kept marks the lock of a target on which a command of the run may still be
-- running although the run has gone on without it (a docker exec that timed out,
-- for example). The end of the run does not release such a lock, a person does.
-- The locks that exist before this migration are not marked.
ALTER TABLE locks ADD COLUMN kept INTEGER NOT NULL DEFAULT 0;
