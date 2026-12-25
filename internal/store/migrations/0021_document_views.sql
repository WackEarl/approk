-- Which documents a user has opened: the inbox lists the documents shared
-- freely by a client that this user has not opened yet. One row per user and
-- document; the row is removed with the document. The documents that exist
-- now count as read for every user that exists now (no flood after the
-- update).
--
-- Not reversible: an older binary does not know this migration and refuses to
-- start on the migrated database.
CREATE TABLE document_views (
  user_id TEXT NOT NULL, document_id TEXT NOT NULL, seen_at TEXT NOT NULL,
  PRIMARY KEY (user_id, document_id)) WITHOUT ROWID;
CREATE INDEX document_views_document ON document_views (document_id);
INSERT INTO document_views (user_id, document_id, seen_at)
  SELECT u.id, d.id, d.created_at FROM users u CROSS JOIN documents d;
