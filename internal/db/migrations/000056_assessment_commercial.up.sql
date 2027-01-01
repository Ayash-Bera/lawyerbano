CREATE TABLE app.assessment_resources (
 id uuid PRIMARY KEY, version integer NOT NULL CHECK(version>0),
 receipt_id uuid NOT NULL REFERENCES app.attachment_receipts(id),
 body jsonb NOT NULL CHECK(jsonb_typeof(body)='object'),
 operation_id uuid NOT NULL REFERENCES app.financial_operations(id)
);
CREATE INDEX assessment_resources_receipt ON app.assessment_resources(receipt_id);
CREATE INDEX assessment_resources_operation ON app.assessment_resources(operation_id);
CREATE TRIGGER immutable_assessment_resource BEFORE UPDATE OR DELETE ON app.assessment_resources FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();

CREATE TABLE app.assessment_resource_grants (
 id uuid PRIMARY KEY REFERENCES app.financial_operations(id),
 order_id uuid NOT NULL REFERENCES app.assessment_orders(id),
 resource_id uuid NOT NULL REFERENCES app.assessment_resources(id),
 account_id uuid NOT NULL REFERENCES app.accounts(id),
 session_id uuid NOT NULL REFERENCES app.identity_sessions(id),
 expires_at timestamptz NOT NULL, consumed_at timestamptz
);
CREATE INDEX assessment_resource_grants_order ON app.assessment_resource_grants(order_id);
CREATE INDEX assessment_resource_grants_resource ON app.assessment_resource_grants(resource_id);
CREATE INDEX assessment_resource_grants_account ON app.assessment_resource_grants(account_id);
CREATE INDEX assessment_resource_grants_session ON app.assessment_resource_grants(session_id);
CREATE FUNCTION app.immutable_assessment_resource_grant() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF TG_OP='DELETE' THEN RAISE EXCEPTION 'resource grant history is retained'; END IF;
 IF (NEW.id,NEW.order_id,NEW.resource_id,NEW.account_id,NEW.session_id,NEW.expires_at)
 IS DISTINCT FROM (OLD.id,OLD.order_id,OLD.resource_id,OLD.account_id,OLD.session_id,OLD.expires_at)
 OR OLD.consumed_at IS NOT NULL OR NEW.consumed_at IS NULL THEN RAISE EXCEPTION 'resource grant is immutable'; END IF;
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION app.immutable_assessment_resource_grant() FROM PUBLIC;
CREATE TRIGGER immutable_assessment_resource_grant BEFORE UPDATE OR DELETE ON app.assessment_resource_grants FOR EACH ROW EXECUTE FUNCTION app.immutable_assessment_resource_grant();
GRANT SELECT,INSERT ON app.assessment_resources TO lawyerbano_runtime;
GRANT SELECT,INSERT,UPDATE ON app.assessment_resource_grants TO lawyerbano_runtime;
DO $$ DECLARE t text; BEGIN
 FOREACH t IN ARRAY ARRAY['assessment_resources','assessment_resource_grants'] LOOP
  EXECUTE format('ALTER TABLE app.%I ENABLE ROW LEVEL SECURITY',t);
  EXECUTE format('CREATE POLICY assessment_backend ON app.%I TO lawyerbano_runtime USING(true) WITH CHECK(true)',t);
 END LOOP;
END $$;
