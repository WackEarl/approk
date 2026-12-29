-- A client can withdraw its own open decision (state cancelled), and an answer
-- can be taken back for a short time: until answer_final_at the row stays open
-- with the answer in it, an empty value means that there is no such answer.
--
-- SQLite cannot change the CHECK of a column, so the table is made again. No
-- foreign key points to it. The indexes go with the old table.
CREATE TABLE decisions_new (
  id TEXT PRIMARY KEY, client_id TEXT NOT NULL,
  question TEXT NOT NULL, options TEXT NOT NULL,            -- JSON [{key,label,recommended}]
  document_id TEXT NOT NULL DEFAULT '', ticket_url TEXT NOT NULL DEFAULT '',
  allow_comment INTEGER NOT NULL DEFAULT 1,
  state TEXT NOT NULL CHECK (state IN ('open','answered','expired','cancelled')),
  answer_key TEXT NOT NULL DEFAULT '', answer_comment TEXT NOT NULL DEFAULT '',
  answered_by TEXT NOT NULL DEFAULT '', answered_at TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL, expires_at TEXT NOT NULL,
  multiple INTEGER NOT NULL DEFAULT 0,
  min_choices INTEGER NOT NULL DEFAULT 1,
  max_choices INTEGER NOT NULL DEFAULT 1,
  allow_other INTEGER NOT NULL DEFAULT 0,
  answer_final_at TEXT NOT NULL DEFAULT '');
INSERT INTO decisions_new (id, client_id, question, options, document_id, ticket_url, allow_comment, state,
    answer_key, answer_comment, answered_by, answered_at, created_at, expires_at, multiple, min_choices, max_choices, allow_other)
  SELECT id, client_id, question, options, document_id, ticket_url, allow_comment, state,
    answer_key, answer_comment, answered_by, answered_at, created_at, expires_at, multiple, min_choices, max_choices, allow_other
  FROM decisions;
DROP TABLE decisions;
ALTER TABLE decisions_new RENAME TO decisions;
CREATE INDEX decisions_open ON decisions (state, expires_at);
CREATE INDEX decisions_client ON decisions (client_id, created_at);
