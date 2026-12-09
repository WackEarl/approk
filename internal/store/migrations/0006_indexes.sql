-- Indexes for the default queries: the run list (newest first, optionally
-- for one client) and the audit entries of one run. Without them both are
-- full scans that grow with every run, because run rows are kept forever.
CREATE INDEX runs_created ON runs (created_at, id);
CREATE INDEX runs_client_created ON runs (client_id, created_at, id);
CREATE INDEX audit_run ON audit (run_id);
