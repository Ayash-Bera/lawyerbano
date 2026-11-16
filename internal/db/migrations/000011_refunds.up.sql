CREATE TABLE app.finance_operation_resources (
 operation_id uuid PRIMARY KEY REFERENCES app.financial_operations(id),
 resource_kind text NOT NULL CHECK(resource_kind IN ('refund','dispute','reconciliation','document','export')),
 resource_id uuid NOT NULL,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX finance_operation_resource ON app.finance_operation_resources(resource_kind,resource_id,operation_id);
CREATE TRIGGER finance_resource_immutable BEFORE UPDATE OR DELETE ON app.finance_operation_resources FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();

CREATE TABLE app.refund_cases (
 id uuid PRIMARY KEY REFERENCES app.financial_operations(id),
 order_id uuid NOT NULL REFERENCES app.checkout_orders(id),
 requester_id uuid NOT NULL REFERENCES app.accounts(id),
 policy_version_id uuid NOT NULL REFERENCES app.catalog_policy_versions(id),
 reason text NOT NULL CHECK(length(reason) BETWEEN 1 AND 2000),
 approval_status text NOT NULL DEFAULT 'requested' CHECK(approval_status IN ('requested','approved','rejected','canceled')),
 execution_status text NOT NULL DEFAULT 'not_submitted' CHECK(execution_status IN ('not_submitted','submitting','pending','unknown','processed','failed','canceled')),
 amount_paise bigint CHECK(amount_paise BETWEEN 100 AND 9000000000000000),
 currency text NOT NULL DEFAULT 'INR' CHECK(currency='INR'),
 access_treatment text CHECK(access_treatment IN ('retain','revoke')),
 effective_access text NOT NULL DEFAULT 'unchanged' CHECK(effective_access IN ('unchanged','retained','revoked','pending_review')),
 decision_actor_id uuid REFERENCES app.accounts(id),
 decision_reason text CHECK(length(decision_reason) BETWEEN 1 AND 2000),
 decided_at timestamptz,
 provider_refund_id text,
 revision bigint NOT NULL DEFAULT 1 CHECK(revision>0),
 change_operation_id uuid NOT NULL REFERENCES app.financial_operations(id),
 last_operation_id uuid NOT NULL REFERENCES app.financial_operations(id),
 claim_token uuid, claim_expires_at timestamptz,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 processed_at timestamptz,
 CHECK((amount_paise IS NULL)=(access_treatment IS NULL)),
 CHECK((decision_actor_id IS NULL)=(decision_reason IS NULL) AND (decision_actor_id IS NULL)=(decided_at IS NULL)),
 CHECK(approval_status<>'approved' OR (amount_paise IS NOT NULL AND decision_actor_id IS NOT NULL)),
 CHECK(approval_status NOT IN ('requested','rejected') OR amount_paise IS NULL),
 CHECK(approval_status<>'requested' OR decision_actor_id IS NULL),
 CHECK(approval_status<>'rejected' OR decision_actor_id IS NOT NULL),
 CHECK(execution_status IN ('not_submitted','canceled') OR amount_paise IS NOT NULL),
 CHECK(execution_status NOT IN ('pending','processed') OR provider_refund_id IS NOT NULL),
 CHECK((execution_status='processed')=(processed_at IS NOT NULL)),
 CHECK((claim_token IS NULL)=(claim_expires_at IS NULL))
);
CREATE INDEX refund_case_order ON app.refund_cases(order_id,id);
CREATE INDEX refund_case_requester ON app.refund_cases(requester_id,id);
CREATE INDEX refund_case_review ON app.refund_cases(approval_status,id);
CREATE INDEX refund_case_recovery ON app.refund_cases(updated_at,id) WHERE execution_status IN ('submitting','pending','unknown');

CREATE TABLE app.refund_current_requests (
 order_id uuid PRIMARY KEY REFERENCES app.checkout_orders(id),
 operation_id uuid NOT NULL REFERENCES app.financial_operations(id),
 refund_id uuid REFERENCES app.refund_cases(id),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE TABLE app.refund_decisions (
 id uuid PRIMARY KEY REFERENCES app.financial_operations(id),
 refund_id uuid NOT NULL REFERENCES app.refund_cases(id),
 actor_id uuid NOT NULL REFERENCES app.accounts(id),
 decision text NOT NULL CHECK(decision IN ('approve','reject','cancel')),
 amount_paise bigint CHECK(amount_paise BETWEEN 100 AND 9000000000000000),
 access_treatment text CHECK(access_treatment IN ('retain','revoke')),
 reason text NOT NULL CHECK(length(reason) BETWEEN 1 AND 2000),
 revision bigint NOT NULL CHECK(revision>0),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 CHECK((amount_paise IS NULL)=(access_treatment IS NULL)),
 CHECK(decision<>'approve' OR amount_paise IS NOT NULL),
 CHECK(decision<>'reject' OR amount_paise IS NULL)
);
CREATE INDEX refund_decision_case ON app.refund_decisions(refund_id,revision);
CREATE TRIGGER refund_decision_immutable BEFORE UPDATE OR DELETE ON app.refund_decisions FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();

CREATE TABLE app.refund_dispatches (
 refund_id uuid PRIMARY KEY REFERENCES app.refund_cases(id),
 approval_operation_id uuid UNIQUE NOT NULL REFERENCES app.refund_decisions(id),
 approval_revision bigint NOT NULL CHECK(approval_revision>0),
 merchant_context text NOT NULL,
 payment_id text NOT NULL,
 idempotency_key uuid UNIQUE NOT NULL,
 receipt uuid UNIQUE NOT NULL,
 amount_paise bigint NOT NULL CHECK(amount_paise BETWEEN 100 AND 9000000000000000),
 currency text NOT NULL CHECK(currency='INR'),
 access_treatment text NOT NULL CHECK(access_treatment IN ('retain','revoke')),
 payload bytea NOT NULL CHECK(octet_length(payload) BETWEEN 1 AND 4096),
 payload_hash bytea NOT NULL CHECK(octet_length(payload_hash)=32),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX refund_dispatch_payment ON app.refund_dispatches(merchant_context,payment_id,refund_id);
CREATE FUNCTION app.check_refund_dispatch_approval() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog,app AS $$
BEGIN
 IF NOT EXISTS (
  SELECT 1 FROM app.refund_decisions d
  WHERE d.id=NEW.approval_operation_id AND d.refund_id=NEW.refund_id AND d.decision='approve'
   AND d.revision=NEW.approval_revision AND d.amount_paise=NEW.amount_paise
   AND d.access_treatment=NEW.access_treatment
 ) THEN
  RAISE EXCEPTION 'refund dispatch approval mismatch' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER refund_dispatch_approval BEFORE INSERT ON app.refund_dispatches FOR EACH ROW EXECUTE FUNCTION app.check_refund_dispatch_approval();
CREATE TRIGGER refund_dispatch_immutable BEFORE UPDATE OR DELETE ON app.refund_dispatches FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();

CREATE TABLE app.refund_observations (
 id uuid PRIMARY KEY REFERENCES app.financial_operations(id),
 refund_id uuid NOT NULL REFERENCES app.refund_cases(id),
 merchant_context text NOT NULL,
 payment_id text NOT NULL,
 provider_refund_id text NOT NULL,
 observation bytea NOT NULL,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX refund_observation_case ON app.refund_observations(refund_id,created_at);
CREATE INDEX refund_observation_provider ON app.refund_observations(merchant_context,provider_refund_id);
CREATE TRIGGER refund_observation_immutable BEFORE UPDATE OR DELETE ON app.refund_observations FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();

GRANT SELECT,INSERT,UPDATE ON app.refund_cases,app.refund_current_requests TO lawyerbano_runtime;
GRANT SELECT,INSERT ON app.finance_operation_resources,app.refund_decisions,app.refund_dispatches,app.refund_observations TO lawyerbano_runtime;
DO $$ DECLARE table_name text; BEGIN
 FOREACH table_name IN ARRAY ARRAY['finance_operation_resources','refund_cases','refund_current_requests','refund_decisions','refund_dispatches','refund_observations'] LOOP
  EXECUTE format('ALTER TABLE app.%I ENABLE ROW LEVEL SECURITY',table_name);
  EXECUTE format('CREATE POLICY refund_backend ON app.%I TO lawyerbano_runtime USING(true) WITH CHECK(true)',table_name);
 END LOOP;
END $$;
