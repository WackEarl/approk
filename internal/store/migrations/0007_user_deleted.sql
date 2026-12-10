-- Deleted users stay as a row, so runs and approvals they requested still show
-- their name. They are hidden from the user lists and can no longer sign in.
ALTER TABLE users ADD COLUMN deleted INTEGER NOT NULL DEFAULT 0;
