DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM app.assessment_orders WHERE gateway IS NOT NULL) THEN
  RAISE EXCEPTION 'gateway-bound assessment history prevents downgrade';
 END IF;
END $$;
CREATE OR REPLACE FUNCTION app.immutable_assessment_order_terms() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF (NEW.id,NEW.account_id,NEW.choice_id,NEW.attempt_id,NEW.snapshot,NEW.merchant_context,NEW.receipt,NEW.created_at,NEW.expires_at)
 IS DISTINCT FROM (OLD.id,OLD.account_id,OLD.choice_id,OLD.attempt_id,OLD.snapshot,OLD.merchant_context,OLD.receipt,OLD.created_at,OLD.expires_at)
 THEN RAISE EXCEPTION 'assessment order terms are immutable'; END IF;
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION app.immutable_assessment_order_terms() FROM PUBLIC;
ALTER TABLE app.assessment_orders DROP CONSTRAINT assessment_gateway_shape,
 DROP COLUMN gateway, DROP COLUMN payment_customer, DROP COLUMN payment_session_id;
