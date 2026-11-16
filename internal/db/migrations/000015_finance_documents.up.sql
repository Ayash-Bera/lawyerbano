CREATE TABLE app.document_series (
 id uuid PRIMARY KEY,
 merchant_context text NOT NULL CHECK(length(merchant_context) BETWEEN 1 AND 200),
 kind text NOT NULL CHECK(kind IN ('invoice','credit_note')),
 financial_period text NOT NULL CHECK(length(financial_period) BETWEEN 1 AND 40),
 prefix text NOT NULL CHECK(length(prefix)<=79),
 padding_width integer NOT NULL CHECK(padding_width BETWEEN 1 AND 19),
 valid_from timestamptz NOT NULL,
 valid_until timestamptz NOT NULL CHECK(valid_until>valid_from),
 next_sequence bigint NOT NULL CHECK(next_sequence>0)
);
CREATE FUNCTION app.guard_document_series() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog,app AS $$
BEGIN
 IF TG_OP='DELETE' OR NEW.next_sequence<>OLD.next_sequence+1
  OR (to_jsonb(NEW)-'next_sequence') IS DISTINCT FROM (to_jsonb(OLD)-'next_sequence') THEN
  RAISE EXCEPTION 'immutable document series' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER document_series_guard BEFORE UPDATE OR DELETE ON app.document_series FOR EACH ROW EXECUTE FUNCTION app.guard_document_series();

CREATE TABLE app.document_approvals (
 document_id uuid PRIMARY KEY,
 order_id uuid NOT NULL REFERENCES app.checkout_orders(id),
 refund_id uuid REFERENCES app.refund_cases(id),
 source_operation_id uuid NOT NULL REFERENCES app.financial_operations(id),
 tax_profile_version_id uuid NOT NULL REFERENCES app.tax_profile_versions(id),
 approval_ref text NOT NULL CHECK(length(approval_ref) BETWEEN 1 AND 500),
 content bytea NOT NULL CHECK(octet_length(content) BETWEEN 1 AND 65536),
 content_hash bytea NOT NULL CHECK(octet_length(content_hash)=32),
 series_id uuid NOT NULL REFERENCES app.document_series(id),
 template_id text NOT NULL CHECK(template_id='lawyerbano-finance-v1'),
 template_version integer NOT NULL CHECK(template_version=1),
 locale text NOT NULL CHECK(locale='en-IN'),
 image_id text NOT NULL CHECK(image_id ~ '^sha256:[0-9a-f]{64}$'),
 manifest_sha256 text NOT NULL CHECK(manifest_sha256 ~ '^[0-9a-f]{64}$')
);
CREATE INDEX document_approval_order ON app.document_approvals(order_id);
CREATE INDEX document_approval_refund ON app.document_approvals(refund_id) WHERE refund_id IS NOT NULL;
CREATE INDEX document_approval_source ON app.document_approvals(source_operation_id);
CREATE INDEX document_approval_tax ON app.document_approvals(tax_profile_version_id);
CREATE INDEX document_approval_series ON app.document_approvals(series_id);
CREATE TRIGGER document_approval_immutable BEFORE UPDATE OR DELETE ON app.document_approvals FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();

CREATE TABLE app.finance_documents (
 id uuid PRIMARY KEY,
 order_id uuid NOT NULL REFERENCES app.checkout_orders(id),
 refund_id uuid UNIQUE REFERENCES app.refund_cases(id),
 kind text NOT NULL CHECK(kind IN ('invoice','credit_note')),
 student_id uuid NOT NULL REFERENCES app.accounts(id),
 source_operation_id uuid NOT NULL REFERENCES app.financial_operations(id),
 source_hash bytea NOT NULL CHECK(octet_length(source_hash)=32),
 original_document_id uuid REFERENCES app.finance_documents(id),
 status text NOT NULL CHECK(status IN ('awaiting_approval','reserved','render_pending','ready','held')),
 revision bigint NOT NULL CHECK(revision>0),
 change_operation_id uuid NOT NULL REFERENCES app.financial_operations(id),
 last_operation_id uuid NOT NULL REFERENCES app.financial_operations(id),
 CHECK((kind='invoice' AND refund_id IS NULL AND original_document_id IS NULL) OR (kind='credit_note' AND refund_id IS NOT NULL AND original_document_id IS NOT NULL)),
 CHECK(original_document_id IS NULL OR original_document_id<>id)
);
CREATE UNIQUE INDEX document_invoice_order ON app.finance_documents(order_id) WHERE kind='invoice';
CREATE INDEX document_order ON app.finance_documents(order_id,id);
CREATE INDEX document_student ON app.finance_documents(student_id,id);
CREATE INDEX document_source ON app.finance_documents(source_operation_id);
CREATE INDEX document_original ON app.finance_documents(original_document_id) WHERE original_document_id IS NOT NULL;
CREATE INDEX document_pending ON app.finance_documents(id) WHERE status='render_pending';
CREATE FUNCTION app.guard_finance_document() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog,app AS $$
BEGIN
 IF TG_OP='DELETE' OR (to_jsonb(NEW)-ARRAY['status','revision','change_operation_id','last_operation_id']) IS DISTINCT FROM (to_jsonb(OLD)-ARRAY['status','revision','change_operation_id','last_operation_id'])
  OR NEW.revision<OLD.revision OR NEW.revision>OLD.revision+1
  OR (OLD.status='ready' AND NEW IS DISTINCT FROM OLD) THEN
  RAISE EXCEPTION 'immutable document identity' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER finance_document_guard BEFORE UPDATE OR DELETE ON app.finance_documents FOR EACH ROW EXECUTE FUNCTION app.guard_finance_document();

CREATE TABLE app.document_allocations (
 document_id uuid PRIMARY KEY REFERENCES app.finance_documents(id),
 approval_document_id uuid UNIQUE NOT NULL REFERENCES app.document_approvals(document_id),
 series_id uuid NOT NULL REFERENCES app.document_series(id),
 kind text NOT NULL CHECK(kind IN ('invoice','credit_note')),
 number text NOT NULL CHECK(length(number) BETWEEN 1 AND 80),
 financial_period text NOT NULL CHECK(length(financial_period) BETWEEN 1 AND 40),
 issued_at timestamptz NOT NULL,
 snapshot bytea NOT NULL CHECK(octet_length(snapshot) BETWEEN 1 AND 262144),
 snapshot_hash bytea NOT NULL CHECK(octet_length(snapshot_hash)=32),
 operation_id uuid UNIQUE NOT NULL REFERENCES app.financial_operations(id),
 CHECK(document_id=approval_document_id),
 UNIQUE(kind,financial_period,number)
);
CREATE INDEX document_allocation_series ON app.document_allocations(series_id);
CREATE TRIGGER document_allocation_immutable BEFORE UPDATE OR DELETE ON app.document_allocations FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();

CREATE TABLE app.document_render_requests (
 operation_id uuid PRIMARY KEY REFERENCES app.financial_operations(id),
 document_id uuid NOT NULL REFERENCES app.document_allocations(document_id),
 actor_id uuid NOT NULL REFERENCES app.accounts(id),
 snapshot_hash bytea NOT NULL CHECK(octet_length(snapshot_hash)=32)
);
CREATE INDEX document_request_document ON app.document_render_requests(document_id);
CREATE INDEX document_request_actor ON app.document_render_requests(actor_id);
CREATE TRIGGER document_request_immutable BEFORE UPDATE OR DELETE ON app.document_render_requests FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();

CREATE TABLE app.document_render_results (
 operation_id uuid PRIMARY KEY REFERENCES app.financial_operations(id),
 document_id uuid NOT NULL REFERENCES app.finance_documents(id),
 request_operation_id uuid UNIQUE NOT NULL REFERENCES app.document_render_requests(operation_id),
 result bytea NOT NULL CHECK(octet_length(result) BETWEEN 1 AND 2048)
);
CREATE INDEX document_result_document ON app.document_render_results(document_id);
CREATE TRIGGER document_result_immutable BEFORE UPDATE OR DELETE ON app.document_render_results FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();

CREATE TABLE app.document_artifacts (
 document_id uuid PRIMARY KEY REFERENCES app.finance_documents(id),
 result_operation_id uuid UNIQUE NOT NULL REFERENCES app.document_render_results(operation_id),
 object_key text UNIQUE NOT NULL CHECK(object_key='finance/documents/'||document_id::text||'.pdf'),
 sha256 text NOT NULL CHECK(sha256 ~ '^[0-9a-f]{64}$'),
 size bigint NOT NULL CHECK(size BETWEEN 1 AND 10485760),
 image_id text NOT NULL CHECK(image_id ~ '^sha256:[0-9a-f]{64}$'),
 manifest_sha256 text NOT NULL CHECK(manifest_sha256 ~ '^[0-9a-f]{64}$')
);
CREATE TRIGGER document_artifact_immutable BEFORE UPDATE OR DELETE ON app.document_artifacts FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();

GRANT SELECT ON app.document_series,app.document_approvals TO lawyerbano_runtime;
GRANT UPDATE(next_sequence) ON app.document_series TO lawyerbano_runtime;
GRANT SELECT,INSERT ON app.finance_documents,app.document_allocations,app.document_render_requests,app.document_render_results,app.document_artifacts TO lawyerbano_runtime;
GRANT UPDATE(status,revision,change_operation_id,last_operation_id) ON app.finance_documents TO lawyerbano_runtime;
DO $$ DECLARE table_name text; BEGIN
 FOREACH table_name IN ARRAY ARRAY['document_series','document_approvals','finance_documents','document_allocations','document_render_requests','document_render_results','document_artifacts'] LOOP
  EXECUTE format('ALTER TABLE app.%I ENABLE ROW LEVEL SECURITY',table_name);
  EXECUTE format('CREATE POLICY document_backend ON app.%I TO lawyerbano_runtime USING(true) WITH CHECK(true)',table_name);
 END LOOP;
END $$;
