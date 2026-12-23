-- A decision is a question of a client to a person: a few options, one of
-- which the person picks. It has no code, no hash and no run. The context of
-- a decision is a document (see documents); decisions only keep its id, so
-- the document follows documents.retention and the row stays. An empty
-- document_id means none. options is a JSON list of {key, label,
-- recommended}.
CREATE TABLE decisions (
  id TEXT PRIMARY KEY, client_id TEXT NOT NULL,
  question TEXT NOT NULL, options TEXT NOT NULL,            -- JSON [{key,label,recommended}]
  document_id TEXT NOT NULL DEFAULT '', ticket_url TEXT NOT NULL DEFAULT '',
  allow_comment INTEGER NOT NULL DEFAULT 1,
  state TEXT NOT NULL CHECK (state IN ('open','answered','expired')),
  answer_key TEXT NOT NULL DEFAULT '', answer_comment TEXT NOT NULL DEFAULT '',
  answered_by TEXT NOT NULL DEFAULT '', answered_at TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL, expires_at TEXT NOT NULL);
CREATE INDEX decisions_open ON decisions (state, expires_at);
CREATE INDEX decisions_client ON decisions (client_id, created_at);
