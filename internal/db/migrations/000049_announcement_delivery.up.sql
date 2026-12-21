ALTER TABLE app.announcement_outbox
 ADD COLUMN email_key uuid NOT NULL DEFAULT gen_random_uuid(),
 ADD COLUMN push_key uuid NOT NULL DEFAULT gen_random_uuid(),
 ADD COLUMN email_receipt uuid,
 ADD COLUMN push_receipt uuid,
 ADD COLUMN provider_binding text NOT NULL DEFAULT '',
 ADD COLUMN generation bigint NOT NULL DEFAULT 0 CHECK(generation BETWEEN 0 AND 5),
 ADD COLUMN first_attempt_at timestamptz,
 ADD COLUMN lease_until timestamptz,
 ADD COLUMN next_attempt_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 ADD COLUMN delivery_status text GENERATED ALWAYS AS
  (CASE WHEN email_receipt IS NOT NULL AND push_receipt IS NOT NULL THEN 'sent' ELSE 'pending_delivery' END) STORED,
 ADD CONSTRAINT announcement_delivery_claim CHECK(
  (generation=0 AND first_attempt_at IS NULL AND lease_until IS NULL AND provider_binding='' AND email_receipt IS NULL AND push_receipt IS NULL)
  OR (generation>0 AND first_attempt_at IS NOT NULL AND lease_until IS NOT NULL AND length(provider_binding)=64));
CREATE INDEX announcement_delivery_due ON app.announcement_outbox(next_attempt_at,event_id,account_id)
 WHERE delivery_status='pending_delivery' AND generation<5;
DROP TRIGGER announcement_outbox_immutable ON app.announcement_outbox;
CREATE FUNCTION app.announcement_delivery_guard() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF TG_OP='DELETE' THEN RAISE EXCEPTION 'immutable announcement intent'; END IF;
 IF (NEW.event_id,NEW.account_id,NEW.state,NEW.created_at,NEW.email_key,NEW.push_key)
  IS DISTINCT FROM (OLD.event_id,OLD.account_id,OLD.state,OLD.created_at,OLD.email_key,OLD.push_key)
  OR (OLD.first_attempt_at IS NOT NULL AND (NEW.first_attempt_at,NEW.provider_binding) IS DISTINCT FROM (OLD.first_attempt_at,OLD.provider_binding))
  OR (OLD.email_receipt IS NOT NULL AND NEW.email_receipt IS DISTINCT FROM OLD.email_receipt)
  OR (OLD.push_receipt IS NOT NULL AND NEW.push_receipt IS DISTINCT FROM OLD.push_receipt)
  OR NEW.generation<OLD.generation OR NEW.generation>OLD.generation+1
 THEN RAISE EXCEPTION 'immutable announcement delivery evidence'; END IF;
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION app.announcement_delivery_guard() FROM PUBLIC;
CREATE TRIGGER announcement_outbox_immutable BEFORE UPDATE OR DELETE ON app.announcement_outbox
 FOR EACH ROW EXECUTE FUNCTION app.announcement_delivery_guard();
GRANT UPDATE(email_receipt,push_receipt,provider_binding,generation,first_attempt_at,lease_until,next_attempt_at)
 ON app.announcement_outbox TO lawyerbano_runtime;
