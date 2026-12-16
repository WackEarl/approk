-- A run request can name a document (see documents) that the approver reads
-- with the approval. It is a pointer: the document stays where it is, is not
-- part of any hash and is not versioned. An empty value means none.
ALTER TABLE runs ADD COLUMN document_id TEXT NOT NULL DEFAULT '';

-- The optional comment of an approver or a denier is kept with each vote (see
-- approval_votes and submission_votes), so that with several approvals needed
-- (approvals.min_approvals) the comments of the earlier votes are not lost.
-- The comment of the decision itself stays where it was: in deny_reason of
-- the approval or the saved version, the column that older versions use for a
-- denial. An empty value means no comment.
ALTER TABLE approval_votes ADD COLUMN comment TEXT NOT NULL DEFAULT '';
ALTER TABLE submission_votes ADD COLUMN comment TEXT NOT NULL DEFAULT '';
