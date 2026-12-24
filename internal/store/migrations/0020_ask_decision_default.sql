-- ask_decision is on by default (#548): the right was off for every client of 1.2.0-rc2,
-- and a stored false cannot tell 'never set' from 'switched off on purpose', so
-- every client that is not revoked gets it. It can be switched off per client
-- again (approk client set NAME --ask-decision=false). Revoked clients stay as they are.
UPDATE clients SET permissions = json_set(permissions, '$.ask_decision', json('true')) WHERE revoked_at = '';
