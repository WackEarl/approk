package store

import (
	"context"
	"time"
)

// A user has "seen" a document once they opened its page. The inbox lists the
// documents a client shared freely (not as the context of a decision, not as
// the attachment of a run) that this user has not seen yet (migration 0021).

// unseenWhere selects the documents of a user's inbox: created since a given
// time, not seen by the user, and neither the context of a decision nor the
// attachment of a run. Arguments: user, since.
const unseenWhere = `created_at >= ?2
  AND id NOT IN (SELECT document_id FROM document_views WHERE user_id = ?1)
  AND id NOT IN (SELECT document_id FROM decisions WHERE document_id <> '')
  AND id NOT IN (SELECT document_id FROM runs WHERE document_id <> '')`

// UnseenDocuments lists the freely shared documents created at or after
// since that the user has not opened, newest first, at most limit.
func (s *Store) UnseenDocuments(ctx context.Context, userID string, since time.Time, limit int) ([]*Document, error) {
	return s.queryDocs(ctx, `SELECT `+docCols+` FROM documents WHERE `+unseenWhere+` ORDER BY created_at DESC, id DESC LIMIT ?3`,
		userID, ts(since), limit)
}

// MarkDocumentSeen records that the user opened the document. A second call
// changes nothing.
func (s *Store) MarkDocumentSeen(ctx context.Context, userID, documentID string) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO document_views (user_id, document_id, seen_at) VALUES (?, ?, ?)`,
		userID, documentID, ts(now()))
	return err
}

// MarkDocumentsSeen records every document that UnseenDocuments lists for the
// user at since (all of them, not only the first page) as seen.
func (s *Store) MarkDocumentsSeen(ctx context.Context, userID string, since time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO document_views (user_id, document_id, seen_at)
		SELECT ?1, id, ?3 FROM documents WHERE `+unseenWhere, userID, ts(since), ts(now()))
	return err
}
