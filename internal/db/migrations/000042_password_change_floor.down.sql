DO $$
BEGIN
 PERFORM singleton FROM app.security_guard WHERE singleton FOR UPDATE;
 IF NOT FOUND THEN
  RAISE EXCEPTION 'password floor rollback requires security guard' USING ERRCODE='55000';
 END IF;
 IF (SELECT held FROM app.recovery_barrier WHERE singleton FOR UPDATE) IS DISTINCT FROM TRUE THEN
  RAISE EXCEPTION 'password floor rollback requires recovery hold' USING ERRCODE='55000';
 END IF;
 LOCK TABLE app.identity_security IN ACCESS EXCLUSIVE MODE;
 LOCK TABLE app.login_transactions IN ACCESS EXCLUSIVE MODE;
 IF EXISTS(SELECT 1 FROM app.identity_security WHERE password_reset_floor_at IS NOT NULL) THEN
  RAISE EXCEPTION 'password floor rollback would erase revocation evidence' USING ERRCODE='55000';
 END IF;
 IF EXISTS(SELECT 1 FROM app.login_transactions WHERE reauthentication_session_id IS NOT NULL) THEN
  RAISE EXCEPTION 'password floor rollback would erase reauthentication binding' USING ERRCODE='55000';
 END IF;
END;
$$;
ALTER TABLE app.login_transactions
 DROP CONSTRAINT reauthentication_binding_complete,
 DROP COLUMN reauthentication_session_id,
 DROP COLUMN reauthentication_generation,
 DROP COLUMN reauthentication_issuer,
 DROP COLUMN reauthentication_subject;
DROP TRIGGER password_reset_floor_monotonic ON app.identity_security;
DROP FUNCTION app.guard_password_reset_floor();
ALTER TABLE app.identity_security
 DROP CONSTRAINT password_reset_floor_complete,
 DROP CONSTRAINT password_reset_floor_hash_size,
 DROP CONSTRAINT password_reset_floor_precision,
 DROP COLUMN password_reset_floor_at,
 DROP COLUMN password_reset_floor_operation_id,
 DROP COLUMN password_reset_floor_semantic_hash,
 DROP COLUMN password_reset_floor_revision;
