-- create asks the reviews of a held approval one after the other, after the
-- approval row exists. reviews_asked_at is when it was done with all of them.
-- Until then "every review is answered" cannot be concluded from the review
-- rows (a crash between two reviews leaves some answered and some never
-- asked), so a hold whose reviews were not all asked waits for hold_until.
-- A hold that exists before this migration keeps its behaviour: its reviews
-- count as asked.
ALTER TABLE approvals ADD COLUMN reviews_asked_at TEXT NOT NULL DEFAULT '';
UPDATE approvals SET reviews_asked_at = created_at WHERE hold_until != '';
