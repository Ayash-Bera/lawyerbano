ALTER TABLE app.assessment_orders ALTER COLUMN attempt_id DROP NOT NULL;
ALTER TABLE app.assessment_attempts ALTER COLUMN browser_hash DROP NOT NULL;
ALTER TABLE app.assessment_attempts
 ADD COLUMN access_order_id uuid,
 ADD COLUMN access_operation_id uuid UNIQUE REFERENCES app.financial_operations(id),
 ADD CONSTRAINT assessment_attempt_paid_item FOREIGN KEY(access_order_id,offer_id) REFERENCES app.assessment_order_items(order_id,offer_id);
DO $$ DECLARE c text; BEGIN
 SELECT conname INTO STRICT c FROM pg_constraint
 WHERE conrelid='app.assessment_attempts'::regclass AND contype='c'
 AND pg_get_constraintdef(oid) LIKE '%account_id IS NULL%bind_operation_id IS NULL%';
 EXECUTE format('ALTER TABLE app.assessment_attempts DROP CONSTRAINT %I',c);
END $$;
ALTER TABLE app.assessment_attempts ADD CONSTRAINT assessment_attempt_ownership CHECK (
 (access_order_id IS NULL AND access_operation_id IS NULL AND browser_hash IS NOT NULL AND (account_id IS NULL)=(bind_operation_id IS NULL))
 OR (access_order_id IS NOT NULL AND access_operation_id IS NOT NULL AND account_id IS NOT NULL AND browser_hash IS NULL)
);
CREATE INDEX assessment_attempts_access_order ON app.assessment_attempts(access_order_id,offer_id);
CREATE FUNCTION app.immutable_assessment_access() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF (NEW.id,NEW.offer_id,NEW.browser_hash,NEW.request_hash,NEW.name,NEW.profile,NEW.started_at,NEW.deadline_at,NEW.access_order_id,NEW.access_operation_id)
 IS DISTINCT FROM (OLD.id,OLD.offer_id,OLD.browser_hash,OLD.request_hash,OLD.name,OLD.profile,OLD.started_at,OLD.deadline_at,OLD.access_order_id,OLD.access_operation_id)
 OR (OLD.access_order_id IS NOT NULL AND NEW.account_id IS DISTINCT FROM OLD.account_id)
 OR (OLD.bind_operation_id IS NOT NULL AND NEW.bind_operation_id IS DISTINCT FROM OLD.bind_operation_id)
 OR (OLD.status<>'in_progress' AND (NEW.status,NEW.answers,NEW.result,NEW.revision) IS DISTINCT FROM (OLD.status,OLD.answers,OLD.result,OLD.revision))
 THEN RAISE EXCEPTION 'assessment access and completed results are immutable'; END IF;
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION app.immutable_assessment_access() FROM PUBLIC;
CREATE TRIGGER immutable_assessment_access BEFORE UPDATE ON app.assessment_attempts FOR EACH ROW EXECUTE FUNCTION app.immutable_assessment_access();
