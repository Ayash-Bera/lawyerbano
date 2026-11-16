CREATE TABLE app.finance_report_requests (
 id uuid PRIMARY KEY REFERENCES app.financial_operations(id),
 actor_id uuid NOT NULL REFERENCES app.accounts(id),
 merchant_context text NOT NULL CHECK(length(merchant_context) BETWEEN 1 AND 200),
 report_date date NOT NULL, epoch bigint NOT NULL CHECK(epoch>0),
 provider_issuer text NOT NULL, provider_subject text NOT NULL, password_reset text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX finance_report_request_actor ON app.finance_report_requests(actor_id,id);
CREATE INDEX finance_report_request_date ON app.finance_report_requests(merchant_context,report_date,id);
CREATE TABLE app.finance_report_dates (
 merchant_context text NOT NULL, report_date date NOT NULL,
 request_id uuid NOT NULL REFERENCES app.finance_report_requests(id),
 PRIMARY KEY(merchant_context,report_date)
);
CREATE INDEX finance_report_date_request ON app.finance_report_dates(request_id);
CREATE TABLE app.finance_reports (
 id uuid PRIMARY KEY REFERENCES app.finance_report_requests(id),
 status text NOT NULL CHECK(status IN ('pending','held')),
 revision bigint NOT NULL DEFAULT 1 CHECK(revision>0),
 observed_at timestamptz, exceptions jsonb NOT NULL DEFAULT '[]' CHECK(jsonb_typeof(exceptions)='array'),
 change_operation_id uuid NOT NULL REFERENCES app.financial_operations(id),
 last_operation_id uuid NOT NULL REFERENCES app.financial_operations(id),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX finance_report_pending ON app.finance_reports(id) WHERE status='pending';
CREATE INDEX finance_report_change ON app.finance_reports(change_operation_id);
CREATE INDEX finance_report_last ON app.finance_reports(last_operation_id);
CREATE TABLE app.finance_report_observations (
 id uuid PRIMARY KEY REFERENCES app.financial_operations(id),
 request_id uuid NOT NULL REFERENCES app.finance_report_requests(id),
 collection bytea NOT NULL CHECK(octet_length(collection) BETWEEN 1 AND 98304),
 collection_hash bytea NOT NULL CHECK(octet_length(collection_hash)=32),
 observed_at timestamptz NOT NULL, locally_complete boolean NOT NULL,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX finance_report_observation_request ON app.finance_report_observations(request_id,id);
CREATE TABLE app.finance_report_rows (
 observation_id uuid NOT NULL REFERENCES app.finance_report_observations(id),
 ordinal integer NOT NULL CHECK(ordinal BETWEEN 0 AND 199),
 entity_id text NOT NULL, source_hash bytea NOT NULL CHECK(octet_length(source_hash)=32),
 source bytea NOT NULL, created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(observation_id,ordinal)
);
CREATE TABLE app.finance_settlements (
 id uuid PRIMARY KEY, merchant_context text NOT NULL, provider_id text NOT NULL,
 observation_id uuid NOT NULL REFERENCES app.finance_report_observations(id),
 provider_snapshot bytea NOT NULL, observed_at timestamptz NOT NULL,
 UNIQUE(merchant_context,provider_id)
);
CREATE INDEX finance_settlement_observation ON app.finance_settlements(observation_id);
CREATE TABLE app.finance_disputes (
 id uuid PRIMARY KEY, merchant_context text NOT NULL, provider_id text NOT NULL,
 observation_id uuid NOT NULL REFERENCES app.finance_report_observations(id),
 provider_snapshot bytea NOT NULL, order_id uuid REFERENCES app.checkout_orders(id),
 purchase_consent boolean NOT NULL DEFAULT false, observed_at timestamptz NOT NULL,
 revision bigint NOT NULL DEFAULT 1 CHECK(revision>0),
 review_status text NOT NULL DEFAULT 'unreviewed' CHECK(review_status IN ('unreviewed','reviewed')),
 review_reason text CHECK(length(review_reason) BETWEEN 1 AND 2000),
 review_actor_id uuid REFERENCES app.accounts(id), access_suspended boolean NOT NULL DEFAULT false,
 change_operation_id uuid NOT NULL REFERENCES app.financial_operations(id),
 last_operation_id uuid NOT NULL REFERENCES app.financial_operations(id),
 UNIQUE(merchant_context,provider_id),
 CHECK((review_status='reviewed')=(review_reason IS NOT NULL)),
 CHECK((review_reason IS NULL)=(review_actor_id IS NULL))
);
CREATE INDEX finance_dispute_observation ON app.finance_disputes(observation_id);
CREATE INDEX finance_dispute_order ON app.finance_disputes(order_id);
CREATE INDEX finance_dispute_actor ON app.finance_disputes(review_actor_id);
CREATE INDEX finance_dispute_change ON app.finance_disputes(change_operation_id);
CREATE INDEX finance_dispute_last ON app.finance_disputes(last_operation_id);
CREATE TABLE app.finance_dispute_reviews (
 id uuid PRIMARY KEY REFERENCES app.financial_operations(id),
 dispute_id uuid NOT NULL REFERENCES app.finance_disputes(id), actor_id uuid NOT NULL REFERENCES app.accounts(id),
 reason text NOT NULL CHECK(length(reason) BETWEEN 1 AND 2000), revision bigint NOT NULL CHECK(revision>0),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX finance_dispute_review_case ON app.finance_dispute_reviews(dispute_id,revision);
CREATE INDEX finance_dispute_review_actor ON app.finance_dispute_reviews(actor_id);
GRANT SELECT,INSERT ON app.finance_report_requests,app.finance_report_observations,app.finance_report_rows,app.finance_dispute_reviews TO lawyerbano_runtime;
GRANT SELECT,INSERT,UPDATE ON app.finance_report_dates,app.finance_reports,app.finance_settlements,app.finance_disputes TO lawyerbano_runtime;
DO $$ DECLARE table_name text; BEGIN
 FOREACH table_name IN ARRAY ARRAY['finance_report_requests','finance_report_observations','finance_report_rows','finance_dispute_reviews'] LOOP
  EXECUTE format('CREATE TRIGGER report_evidence_immutable BEFORE UPDATE OR DELETE ON app.%I FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version()',table_name);
 END LOOP;
 FOREACH table_name IN ARRAY ARRAY['finance_report_requests','finance_report_dates','finance_reports','finance_report_observations','finance_report_rows','finance_settlements','finance_disputes','finance_dispute_reviews'] LOOP
  EXECUTE format('ALTER TABLE app.%I ENABLE ROW LEVEL SECURITY',table_name);
  EXECUTE format('CREATE POLICY report_backend ON app.%I TO lawyerbano_runtime USING(true) WITH CHECK(true)',table_name);
 END LOOP;
END $$;
