-- A decision can take several of its options at once (multiple, with min_choices
-- and max_choices as the limits) or an answer in the person's own words
-- (allow_other). answer_key holds the keys that were picked, separated by commas
-- (a key never has one). A decision from before this migration takes exactly one
-- option.
ALTER TABLE decisions ADD COLUMN multiple INTEGER NOT NULL DEFAULT 0;
ALTER TABLE decisions ADD COLUMN min_choices INTEGER NOT NULL DEFAULT 1;
ALTER TABLE decisions ADD COLUMN max_choices INTEGER NOT NULL DEFAULT 1;
ALTER TABLE decisions ADD COLUMN allow_other INTEGER NOT NULL DEFAULT 0;
