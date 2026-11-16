CREATE TABLE app.finance_exports (
 id uuid PRIMARY KEY REFERENCES app.financial_operations(id),
 actor_id uuid NOT NULL REFERENCES app.accounts(id),
 dataset text NOT NULL CHECK(dataset IN ('payments','refunds')),
 scope_kind text NOT NULL CHECK(scope_kind IN ('platform','course','batch')),
 scope_id text NOT NULL,
 from_day date NOT NULL CHECK(from_day BETWEEN DATE '0001-01-01' AND DATE '9999-12-31'),
 to_day date NOT NULL CHECK(to_day BETWEEN DATE '0001-01-01' AND DATE '9999-12-31'),
 from_at timestamptz NOT NULL,
 to_at timestamptz NOT NULL,
 actor_role text NOT NULL CHECK(actor_role IN ('super_admin','admin','instructor')),
 security_revision bigint NOT NULL CHECK(security_revision>0),
 provider_issuer text NOT NULL CHECK(provider_issuer<>''),
 provider_subject text NOT NULL CHECK(provider_subject<>''),
 password_reset_baseline text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 status text NOT NULL DEFAULT 'queued' CHECK(status IN ('queued','running','ready','failed','held')),
 last_operation_id uuid NOT NULL REFERENCES app.financial_operations(id),
 CHECK(to_day-from_day BETWEEN 1 AND 31),
 CHECK(from_at=from_day::timestamp AT TIME ZONE INTERVAL '+05:30'),
 CHECK(to_at=to_day::timestamp AT TIME ZONE INTERVAL '+05:30'),
 CHECK((scope_kind='platform' AND scope_id='') OR
  (scope_kind IN ('course','batch') AND scope_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' AND scope_id<>'00000000-0000-0000-0000-000000000000'))
);
CREATE INDEX finance_exports_owner ON app.finance_exports(actor_id,id);
CREATE INDEX finance_exports_pending ON app.finance_exports(created_at,id) WHERE status IN ('queued','running');
CREATE INDEX finance_exports_last_operation ON app.finance_exports(last_operation_id);

CREATE TABLE app.finance_export_current_requests (
 actor_id uuid NOT NULL REFERENCES app.accounts(id),
 dataset text NOT NULL CHECK(dataset IN ('payments','refunds')),
 scope_kind text NOT NULL CHECK(scope_kind IN ('platform','course','batch')),
 scope_id text NOT NULL,
 from_day date NOT NULL,
 to_day date NOT NULL,
 operation_id uuid UNIQUE NOT NULL REFERENCES app.financial_operations(id),
 PRIMARY KEY(actor_id,dataset,scope_kind,scope_id,from_day,to_day),
 CHECK(to_day-from_day BETWEEN 1 AND 31),
 CHECK((scope_kind='platform' AND scope_id='') OR
  (scope_kind IN ('course','batch') AND scope_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' AND scope_id<>'00000000-0000-0000-0000-000000000000'))
);

CREATE TABLE app.finance_export_results (
 operation_id uuid PRIMARY KEY REFERENCES app.financial_operations(id),
 export_id uuid UNIQUE NOT NULL REFERENCES app.finance_exports(id),
 result_body bytea NOT NULL CHECK(octet_length(result_body) BETWEEN 1 AND 2048),
 result_sha256 bytea NOT NULL CHECK(octet_length(result_sha256)=32),
 object_key text,
 sha256 text CHECK(sha256 ~ '^[0-9a-f]{64}$'),
 size bigint CHECK(size BETWEEN 1 AND 16777216),
 row_count integer CHECK(row_count BETWEEN 0 AND 10000),
 error_code text CHECK(error_code IN ('export_limit','source_unavailable','storage_unavailable','permission_changed','canceled')),
 recorded_at timestamptz NOT NULL,
 expires_at timestamptz,
 CHECK((object_key IS NOT NULL AND sha256 IS NOT NULL AND size IS NOT NULL AND row_count IS NOT NULL AND error_code IS NULL AND expires_at IS NOT NULL AND expires_at=recorded_at+interval '15 minutes') OR
  (object_key IS NULL AND sha256 IS NULL AND size IS NULL AND row_count IS NULL AND error_code IS NOT NULL AND expires_at IS NULL)),
 CHECK(object_key IS NULL OR object_key='finance/exports/'||export_id::text||'.csv')
);
CREATE TRIGGER finance_export_result_immutable BEFORE UPDATE OR DELETE ON app.finance_export_results FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();

CREATE FUNCTION app.protect_finance_export_request() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog,app AS $$
BEGIN
 IF TG_OP='DELETE' OR
  (to_jsonb(NEW)-'status'-'last_operation_id') IS DISTINCT FROM (to_jsonb(OLD)-'status'-'last_operation_id') THEN
  RAISE EXCEPTION 'export request is immutable' USING ERRCODE='23514';
 END IF;
 IF OLD.status IN ('ready','failed','held') AND NEW IS DISTINCT FROM OLD THEN
  RAISE EXCEPTION 'export result is immutable' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER finance_export_request_immutable BEFORE UPDATE OR DELETE ON app.finance_exports FOR EACH ROW EXECUTE FUNCTION app.protect_finance_export_request();

GRANT SELECT,INSERT ON app.finance_exports,app.finance_export_current_requests,app.finance_export_results TO lawyerbano_runtime;
GRANT UPDATE(status,last_operation_id) ON app.finance_exports TO lawyerbano_runtime;
GRANT UPDATE(operation_id) ON app.finance_export_current_requests TO lawyerbano_runtime;
DO $$ DECLARE table_name text; BEGIN
 FOREACH table_name IN ARRAY ARRAY['finance_exports','finance_export_current_requests','finance_export_results'] LOOP
  EXECUTE format('ALTER TABLE app.%I ENABLE ROW LEVEL SECURITY',table_name);
  EXECUTE format('CREATE POLICY finance_export_backend ON app.%I TO lawyerbano_runtime USING(true) WITH CHECK(true)',table_name);
 END LOOP;
END $$;
