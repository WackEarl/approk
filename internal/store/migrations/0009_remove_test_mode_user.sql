-- Test mode was removed. Instances that ran with it have a disabled account
-- named test-mode (the password hash "!" matches no password). Remove it:
-- first everything that belongs to it, then the row itself. When the account
-- requested a run, the row stays as a deleted user (like a deleted user, see
-- 0007), so the run still shows who asked and the username stays reserved.
-- A user named test-mode that has a real password hash is not touched.
DELETE FROM sessions WHERE user_id IN (SELECT id FROM users WHERE username = 'test-mode' AND password_hash = '!' AND disabled = 1);
DELETE FROM recovery_codes WHERE user_id IN (SELECT id FROM users WHERE username = 'test-mode' AND password_hash = '!' AND disabled = 1);
DELETE FROM push_subscriptions WHERE user_id IN (SELECT id FROM users WHERE username = 'test-mode' AND password_hash = '!' AND disabled = 1);
DELETE FROM push_prefs WHERE user_id IN (SELECT id FROM users WHERE username = 'test-mode' AND password_hash = '!' AND disabled = 1);
DELETE FROM users WHERE username = 'test-mode' AND password_hash = '!' AND disabled = 1
    AND id NOT IN (SELECT user_id FROM runs WHERE user_id != '');
UPDATE users SET deleted = 1, totp_secret = '', totp_enabled = 0, totp_last_step = 0
    WHERE username = 'test-mode' AND password_hash = '!' AND disabled = 1 AND deleted = 0;
