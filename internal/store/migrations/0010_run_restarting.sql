-- A run that restarts approk itself (restarts_approk) waits in the state
-- "restarting" until approk is back. restart_deadline is the time after which
-- the wait is over and the run is interrupted instead; it is empty in every
-- other state.
ALTER TABLE runs ADD COLUMN restart_deadline TEXT NOT NULL DEFAULT '';
