-- A run request can name a document (see documents) that the approver reads
-- with the approval. It is a pointer: the document stays where it is, is not
-- part of any hash and is not versioned. An empty value means none.
ALTER TABLE runs ADD COLUMN document_id TEXT NOT NULL DEFAULT '';
