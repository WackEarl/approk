-- A revert run points at the finished run it reverts. At most one revert of a
-- run is open (waiting for approval, queued, running or reverting) at any
-- time: the index makes the "no second open revert request" rule hold even
-- for two requests that arrive at the same moment.
ALTER TABLE runs ADD COLUMN revert_of TEXT NOT NULL DEFAULT '';
CREATE INDEX runs_revert_of ON runs (revert_of) WHERE revert_of != '';
CREATE UNIQUE INDEX runs_one_open_revert ON runs (revert_of)
    WHERE revert_of != '' AND state IN ('pending_approval', 'dry_run', 'queued', 'running', 'reverting');
