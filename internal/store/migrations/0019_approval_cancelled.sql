-- A run that its client or a user withdrew while it waited for approval ended
-- as run cancelled with the approval closed as denied, so the two looked the
-- same as a refusal by an approver. From now on Engine.Cancel closes such an
-- approval as cancelled. This rewrites the old rows.
--
-- The pair (approval denied, run cancelled) can only come from a withdrawal:
-- Deny sets the run to denied, and a run that is denied is final, so it cannot
-- be cancelled afterwards. A run that was approved and cancelled later keeps
-- the approval state approved.
--
-- It cannot be undone: afterwards nothing tells a withdrawn approval from the
-- denied ones it was stored with.
UPDATE approvals SET state = 'cancelled'
 WHERE state = 'denied'
   AND run_id IN (SELECT id FROM runs WHERE state = 'cancelled');
