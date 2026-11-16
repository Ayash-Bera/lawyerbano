CREATE TABLE app.financial_guard (
 singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton),
 revision bigint NOT NULL DEFAULT 1 CHECK(revision>0)
);
INSERT INTO app.financial_guard(singleton) VALUES(true);
CREATE TABLE app.financial_operations (
 id uuid PRIMARY KEY, kind text NOT NULL, actor_id uuid REFERENCES app.accounts(id),
 order_id uuid, epoch bigint NOT NULL CHECK(epoch>0),
 request_hash bytea NOT NULL CHECK(octet_length(request_hash)=32),
 intent_body bytea NOT NULL, result_body bytea,
 state text NOT NULL DEFAULT 'prepared' CHECK(state IN ('prepared','applied','confirmed')),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 CHECK((state='prepared')=(result_body IS NULL))
);
CREATE INDEX financial_operations_pending ON app.financial_operations(created_at) WHERE state<>'confirmed';
CREATE INDEX financial_operations_actor ON app.financial_operations(actor_id,id);
CREATE INDEX financial_operations_order ON app.financial_operations(order_id,id);
CREATE TABLE app.checkout_attempts (
 student_id uuid NOT NULL REFERENCES app.accounts(id),batch_id uuid NOT NULL REFERENCES app.batches(id),
 operation_id uuid UNIQUE NOT NULL REFERENCES app.financial_operations(id),quote_id uuid NOT NULL,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(), PRIMARY KEY(student_id,batch_id)
);
CREATE TABLE app.tax_profile_versions (
 id uuid PRIMARY KEY, price_version_id uuid UNIQUE NOT NULL REFERENCES app.catalog_price_versions(id),
 approval_ref text NOT NULL CHECK(length(approval_ref) BETWEEN 1 AND 500),
 applicability_ref text NOT NULL CHECK(length(applicability_ref) BETWEEN 1 AND 500),
 total_paise bigint NOT NULL CHECK(total_paise BETWEEN 100 AND 9000000000000000),
 base_paise bigint NOT NULL CHECK(base_paise>=0),
 total_tax_paise bigint NOT NULL CHECK(total_tax_paise>=0),
 components jsonb NOT NULL CHECK(jsonb_typeof(components)='array'),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 CHECK(base_paise+total_tax_paise=total_paise), UNIQUE(id,price_version_id)
);
CREATE TRIGGER tax_profile_immutable BEFORE UPDATE OR DELETE ON app.tax_profile_versions FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();
CREATE TABLE app.payment_quotes (
 id uuid PRIMARY KEY REFERENCES app.financial_operations(id),
 student_id uuid NOT NULL REFERENCES app.accounts(id), course_id uuid NOT NULL REFERENCES app.courses(id),
 batch_id uuid NOT NULL, price_version_id uuid NOT NULL, policy_version_id uuid NOT NULL,
 tax_profile_version_id uuid NOT NULL, merchant_context text NOT NULL,
 snapshot bytea NOT NULL, snapshot_hash bytea NOT NULL CHECK(octet_length(snapshot_hash)=32),
 request_hash bytea NOT NULL CHECK(octet_length(request_hash)=32),
 issued_at timestamptz NOT NULL, expires_at timestamptz NOT NULL CHECK(expires_at>issued_at),
 FOREIGN KEY(batch_id,course_id) REFERENCES app.batches(id,course_id),
 FOREIGN KEY(price_version_id,batch_id) REFERENCES app.catalog_price_versions(id,batch_id),
 FOREIGN KEY(policy_version_id,course_id) REFERENCES app.catalog_policy_versions(id,course_id),
 FOREIGN KEY(tax_profile_version_id,price_version_id) REFERENCES app.tax_profile_versions(id,price_version_id)
);
CREATE INDEX payment_quote_owner ON app.payment_quotes(student_id,id);
ALTER TABLE app.checkout_attempts ADD FOREIGN KEY(quote_id) REFERENCES app.payment_quotes(id);
CREATE TRIGGER quote_immutable BEFORE UPDATE OR DELETE ON app.payment_quotes FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();
CREATE TABLE app.checkout_orders (
 id uuid PRIMARY KEY REFERENCES app.financial_operations(id), quote_id uuid UNIQUE NOT NULL REFERENCES app.payment_quotes(id),
 student_id uuid NOT NULL REFERENCES app.accounts(id), batch_id uuid NOT NULL REFERENCES app.batches(id),
 merchant_context text NOT NULL, receipt text NOT NULL CHECK(length(receipt)<=40),
 provider_order_id text, dispatch_state text NOT NULL DEFAULT 'prepared' CHECK(dispatch_state IN ('prepared','claimed','unknown','associated','rejected')),
 purchase_state bytea NOT NULL, review_reasons jsonb NOT NULL DEFAULT '[]' CHECK(jsonb_typeof(review_reasons)='array'),
 payment_status text NOT NULL DEFAULT 'created', reconciliation_state text NOT NULL DEFAULT 'pending',
 change_operation_id uuid NOT NULL REFERENCES app.financial_operations(id),
 revision bigint NOT NULL DEFAULT 1 CHECK(revision>0),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(), updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 UNIQUE(merchant_context,receipt), UNIQUE(merchant_context,provider_order_id)
);
CREATE INDEX checkout_owner ON app.checkout_orders(student_id,id);
CREATE INDEX checkout_quote ON app.checkout_orders(quote_id);
CREATE TABLE app.payment_observations (
 id uuid PRIMARY KEY REFERENCES app.financial_operations(id), order_id uuid NOT NULL REFERENCES app.checkout_orders(id),
 payment_id text NOT NULL, merchant_context text NOT NULL, observation bytea NOT NULL,
 observed_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX payment_observation_order ON app.payment_observations(order_id,observed_at);
CREATE INDEX payment_observation_provider ON app.payment_observations(merchant_context,payment_id);
CREATE TRIGGER observation_immutable BEFORE UPDATE OR DELETE ON app.payment_observations FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();
CREATE TABLE app.purchase_enrollments (
 student_id uuid NOT NULL REFERENCES app.accounts(id), batch_id uuid NOT NULL REFERENCES app.batches(id),
 order_id uuid UNIQUE NOT NULL REFERENCES app.checkout_orders(id), payment_id text NOT NULL,
 purchase_confirmed_at timestamptz NOT NULL, access_expires_at timestamptz NOT NULL,
 state text NOT NULL CHECK(state IN ('pending_admission','active','suspended','revoked','expired')),
 change_operation_id uuid NOT NULL REFERENCES app.financial_operations(id),
 PRIMARY KEY(student_id,batch_id), CHECK(access_expires_at>purchase_confirmed_at)
);
CREATE TABLE app.purchase_outbox (
 id uuid PRIMARY KEY, order_id uuid NOT NULL REFERENCES app.checkout_orders(id),
 kind text NOT NULL CHECK(kind IN ('invoice','purchase_notification')),
 operation_id uuid NOT NULL REFERENCES app.financial_operations(id), payload bytea NOT NULL,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(), UNIQUE(order_id,kind)
);
CREATE TABLE app.payment_events (
 id uuid PRIMARY KEY, merchant_context text NOT NULL, event_id text NOT NULL CHECK(length(event_id) BETWEEN 1 AND 200),
 body_hash bytea NOT NULL CHECK(octet_length(body_hash)=32), verified_event bytea NOT NULL,
 conflict boolean NOT NULL DEFAULT false, processed_at timestamptz,
 received_at timestamptz NOT NULL DEFAULT clock_timestamp(), UNIQUE(merchant_context,event_id)
);
CREATE INDEX payment_events_pending ON app.payment_events(received_at) WHERE processed_at IS NULL;

GRANT SELECT,UPDATE ON app.financial_guard TO lawyerbano_runtime;
GRANT SELECT ON app.tax_profile_versions TO lawyerbano_runtime;
GRANT SELECT,INSERT ON app.payment_quotes,app.payment_observations,app.purchase_outbox TO lawyerbano_runtime;
GRANT SELECT,INSERT,UPDATE ON app.checkout_attempts TO lawyerbano_runtime;
GRANT SELECT,INSERT,UPDATE ON app.financial_operations,app.checkout_orders,app.purchase_enrollments,app.payment_events TO lawyerbano_runtime;
DO $$ DECLARE table_name text; BEGIN
 FOREACH table_name IN ARRAY ARRAY['financial_guard','financial_operations','checkout_attempts','tax_profile_versions','payment_quotes','checkout_orders','payment_observations','purchase_enrollments','purchase_outbox','payment_events'] LOOP
  EXECUTE format('ALTER TABLE app.%I ENABLE ROW LEVEL SECURITY',table_name);
  EXECUTE format('CREATE POLICY financial_backend ON app.%I TO lawyerbano_runtime USING(true) WITH CHECK(true)',table_name);
 END LOOP;
END $$;
