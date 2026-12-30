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
  AND ` + sharedWhere

// sharedWhere selects the documents a client shared on their own: not the
// context of a decision and not the attachment of a run.
const sharedWhere = `id NOT IN (SELECT document_id FROM decisions WHERE document_id <> '')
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

// ListDocuments lists documents, newest first: with shared only those shared
// on their own, and with query those whose title contains it, taken literally.
// Only the letters A to Z match in both cases.
func (s *Store) ListDocuments(ctx context.Context, shared bool, query string, limit int) ([]*Document, error) {
	q, args := `SELECT `+docCols+` FROM documents WHERE 1 = 1`, []any{}
	if shared {
		q += ` AND ` + sharedWhere
	}
	if query != "" {
		q += ` AND title LIKE ? ESCAPE '\'`
		args = append(args, "%"+likeLiteral.Replace(query)+"%")
	}
	return s.queryDocs(ctx, q+` ORDER BY created_at DESC, id DESC LIMIT ?`, append(args, limit)...)
}

// DocumentUses returns the IDs of the documents that are the context of a
// decision and of those that are attached to a run.
func (s *Store) DocumentUses(ctx context.Context) (decision, run map[string]bool, err error) {
	ids := func(q string) (map[string]bool, error) {
		rows, err := s.db.QueryContext(ctx, q)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := map[string]bool{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return nil, err
			}
			out[id] = true
		}
		return out, rows.Err()
	}
	if decision, err = ids(`SELECT DISTINCT document_id FROM decisions WHERE document_id <> ''`); err != nil {
		return nil, nil, err
	}
	run, err = ids(`SELECT DISTINCT document_id FROM runs WHERE document_id <> ''`)
	return decision, run, err
}
