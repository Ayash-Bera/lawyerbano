DO $$
BEGIN
 PERFORM singleton FROM app.security_guard WHERE singleton FOR UPDATE;
 IF NOT FOUND THEN
  RAISE EXCEPTION 'password floor migration requires security guard' USING ERRCODE='55000';
 END IF;
 IF (SELECT held FROM app.recovery_barrier WHERE singleton FOR UPDATE) IS DISTINCT FROM TRUE THEN
  RAISE EXCEPTION 'password floor migration requires recovery hold' USING ERRCODE='55000';
 END IF;
END;
$$;

ALTER TABLE app.login_transactions
 ADD COLUMN reauthentication_session_id uuid,
 ADD COLUMN reauthentication_generation bigint,
 ADD COLUMN reauthentication_issuer text,
 ADD COLUMN reauthentication_subject text,
 ADD CONSTRAINT reauthentication_binding_complete CHECK (
  (reauthentication_session_id IS NULL AND reauthentication_generation IS NULL AND reauthentication_issuer IS NULL AND reauthentication_subject IS NULL)
  OR (reauthentication_session_id IS NOT NULL AND reauthentication_generation IS NOT NULL AND reauthentication_issuer IS NOT NULL AND reauthentication_subject IS NOT NULL
   AND reauthentication_session_id<>'00000000-0000-0000-0000-000000000000'::uuid
   AND reauthentication_generation>0
   AND octet_length(reauthentication_issuer) BETWEEN 1 AND 512
   AND octet_length(reauthentication_subject) BETWEEN 1 AND 255)
 );

ALTER TABLE app.identity_security
 ADD COLUMN password_reset_floor_at timestamptz,
 ADD COLUMN password_reset_floor_operation_id uuid REFERENCES app.security_operations(id),
 ADD COLUMN password_reset_floor_semantic_hash bytea,
 ADD COLUMN password_reset_floor_revision bigint NOT NULL DEFAULT 0 CHECK(password_reset_floor_revision>=0),
 ADD CONSTRAINT password_reset_floor_complete CHECK (
  (password_reset_floor_at IS NULL AND password_reset_floor_operation_id IS NULL AND password_reset_floor_semantic_hash IS NULL AND password_reset_floor_revision=0)
  OR (password_reset_floor_at IS NOT NULL AND password_reset_floor_operation_id IS NOT NULL AND password_reset_floor_semantic_hash IS NOT NULL AND password_reset_floor_revision>0)
 ),
 ADD CONSTRAINT password_reset_floor_hash_size CHECK(octet_length(password_reset_floor_semantic_hash)=32),
 ADD CONSTRAINT password_reset_floor_precision CHECK(
  password_reset_floor_at IS NULL OR
  (isfinite(password_reset_floor_at) AND date_trunc('milliseconds',password_reset_floor_at)=password_reset_floor_at)
 );

CREATE FUNCTION app.guard_password_reset_floor() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF OLD.password_reset_floor_at IS NOT NULL THEN
  IF NEW.password_reset_floor_at IS NULL OR NEW.password_reset_floor_at<OLD.password_reset_floor_at
   OR NEW.password_reset_floor_revision<OLD.password_reset_floor_revision THEN
   RAISE EXCEPTION 'password reset floor cannot decrease' USING ERRCODE='23514';
  END IF;
  IF NEW.password_reset_floor_at=OLD.password_reset_floor_at AND
   (NEW.password_reset_floor_operation_id IS DISTINCT FROM OLD.password_reset_floor_operation_id
    OR NEW.password_reset_floor_semantic_hash IS DISTINCT FROM OLD.password_reset_floor_semantic_hash
    OR NEW.password_reset_floor_revision<>OLD.password_reset_floor_revision) THEN
   RAISE EXCEPTION 'password reset floor association is immutable' USING ERRCODE='23514';
  END IF;
 END IF;
 IF NEW.password_reset_floor_at IS NOT NULL AND
  (OLD.password_reset_floor_at IS NULL OR NEW.password_reset_floor_at>OLD.password_reset_floor_at) AND
  (NEW.password_reset_floor_revision<>OLD.password_reset_floor_revision+1
   OR NEW.password_reset_floor_operation_id IS NOT DISTINCT FROM OLD.password_reset_floor_operation_id) THEN
  RAISE EXCEPTION 'password reset floor requires original operation and next revision' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END;
$$;
REVOKE ALL ON FUNCTION app.guard_password_reset_floor() FROM PUBLIC;
CREATE TRIGGER password_reset_floor_monotonic BEFORE UPDATE ON app.identity_security
 FOR EACH ROW EXECUTE FUNCTION app.guard_password_reset_floor();
