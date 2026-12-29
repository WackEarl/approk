-- display is what the display block of the action gave for the run (JSON): who
-- asked, the highlighted parameters and the parameters that are shown only under
-- Details. It is empty for a run of an action without the block and for every run
-- that exists before this migration.
ALTER TABLE runs ADD COLUMN display TEXT NOT NULL DEFAULT '';
