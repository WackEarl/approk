-- An approval that asked for reviews (review.required_for) can be held back
-- from the approvers (review.hold_until_answered): it is not in the inbox and
-- sends no notification until the asked reviews are answered or hold_until has
-- passed. hold_until is the end of the hold, kept after the hold ended;
-- released_at is when it ended. An approval is held while hold_until is set
-- and released_at is empty. Both are empty for an approval that was never held,
-- which is every approval that exists before this migration. The deadline of
-- the approval (expires_at) is not changed by a hold.
ALTER TABLE approvals ADD COLUMN hold_until TEXT NOT NULL DEFAULT '';
ALTER TABLE approvals ADD COLUMN released_at TEXT NOT NULL DEFAULT '';
