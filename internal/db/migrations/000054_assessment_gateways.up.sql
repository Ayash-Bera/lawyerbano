ALTER TABLE app.assessment_orders
 ADD COLUMN gateway jsonb,
 ADD COLUMN payment_customer jsonb,
 ADD COLUMN payment_session_id text,
 ADD CONSTRAINT assessment_gateway_shape CHECK (
  (gateway IS NULL AND payment_customer IS NULL AND payment_session_id IS NULL)
  OR (gateway IS NOT NULL AND jsonb_typeof(gateway)='object'
   AND gateway->>'Provider'='cashfree'
   AND gateway->>'Environment' IN ('sandbox','production')
   AND gateway->>'MerchantContext'=merchant_context
   AND payment_customer IS NOT NULL AND jsonb_typeof(payment_customer)='object'
   AND payment_customer->>'ID'=account_id::text
   AND payment_customer->>'Phone' ~ '^[6-9][0-9]{9}$'
   AND length(payment_customer->>'Name') BETWEEN 1 AND 200
   AND length(payment_customer->>'Email') BETWEEN 3 AND 320
   AND gateway->>'APIVersion' ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'
   AND (payment_session_id IS NULL OR length(payment_session_id) BETWEEN 1 AND 4096)) IS TRUE
 );

CREATE OR REPLACE FUNCTION app.immutable_assessment_order_terms() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF (NEW.id,NEW.account_id,NEW.choice_id,NEW.attempt_id,NEW.snapshot,NEW.merchant_context,NEW.receipt,NEW.created_at,NEW.expires_at,NEW.gateway,NEW.payment_customer)
 IS DISTINCT FROM (OLD.id,OLD.account_id,OLD.choice_id,OLD.attempt_id,OLD.snapshot,OLD.merchant_context,OLD.receipt,OLD.created_at,OLD.expires_at,OLD.gateway,OLD.payment_customer)
 THEN RAISE EXCEPTION 'assessment order terms are immutable'; END IF;
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION app.immutable_assessment_order_terms() FROM PUBLIC;
