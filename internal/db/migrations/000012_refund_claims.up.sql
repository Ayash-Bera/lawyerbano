CREATE TABLE app.refund_dispatch_claims (
 operation_id uuid PRIMARY KEY REFERENCES app.financial_operations(id),
 refund_id uuid NOT NULL REFERENCES app.refund_cases(id),
 actor_id uuid NOT NULL REFERENCES app.accounts(id),
 expires_at timestamptz NOT NULL,
 consumed_at timestamptz,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 CHECK(expires_at>created_at),
 CHECK(consumed_at IS NULL OR (consumed_at>=created_at AND consumed_at<expires_at))
);
CREATE INDEX refund_claim_case ON app.refund_dispatch_claims(refund_id,created_at);
CREATE FUNCTION app.guard_refund_claim() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog,app AS $$
BEGIN
 IF TG_OP='DELETE' OR OLD.consumed_at IS NOT NULL OR NEW.consumed_at IS NULL
  OR (to_jsonb(NEW)-'consumed_at') IS DISTINCT FROM (to_jsonb(OLD)-'consumed_at') THEN
  RAISE EXCEPTION 'immutable refund dispatch claim' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER refund_claim_guard BEFORE UPDATE OR DELETE ON app.refund_dispatch_claims FOR EACH ROW EXECUTE FUNCTION app.guard_refund_claim();
ALTER TABLE app.refund_dispatch_claims ENABLE ROW LEVEL SECURITY;
CREATE POLICY refund_claim_backend ON app.refund_dispatch_claims TO lawyerbano_runtime USING(true) WITH CHECK(true);
GRANT SELECT,INSERT ON app.refund_dispatch_claims TO lawyerbano_runtime;
GRANT UPDATE(consumed_at) ON app.refund_dispatch_claims TO lawyerbano_runtime;
