-- Sandbox: configured confinement per part (bound by the approval) and the
-- confinement the executor actually enforced.
ALTER TABLE run_parts ADD COLUMN isolation TEXT NOT NULL DEFAULT '';
ALTER TABLE run_parts ADD COLUMN sandbox TEXT NOT NULL DEFAULT '';
