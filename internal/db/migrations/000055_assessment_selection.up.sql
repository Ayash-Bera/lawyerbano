ALTER TABLE app.assessment_attempts ADD COLUMN selection jsonb
 CHECK(selection IS NULL OR (jsonb_typeof(selection)='object' AND access_order_id IS NOT NULL));
CREATE OR REPLACE FUNCTION app.immutable_assessment_access() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF (NEW.id,NEW.offer_id,NEW.browser_hash,NEW.request_hash,NEW.name,NEW.profile,NEW.started_at,NEW.deadline_at,NEW.access_order_id,NEW.access_operation_id,NEW.selection)
 IS DISTINCT FROM (OLD.id,OLD.offer_id,OLD.browser_hash,OLD.request_hash,OLD.name,OLD.profile,OLD.started_at,OLD.deadline_at,OLD.access_order_id,OLD.access_operation_id,OLD.selection)
 OR (OLD.access_order_id IS NOT NULL AND NEW.account_id IS DISTINCT FROM OLD.account_id)
 OR (OLD.bind_operation_id IS NOT NULL AND NEW.bind_operation_id IS DISTINCT FROM OLD.bind_operation_id)
 OR (OLD.status<>'in_progress' AND (NEW.status,NEW.answers,NEW.result,NEW.revision) IS DISTINCT FROM (OLD.status,OLD.answers,OLD.result,OLD.revision))
 THEN RAISE EXCEPTION 'assessment access and completed results are immutable'; END IF;
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION app.immutable_assessment_access() FROM PUBLIC;
