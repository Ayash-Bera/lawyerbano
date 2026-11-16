CREATE TABLE app.finance_downloads (
 id uuid PRIMARY KEY REFERENCES app.financial_operations(id),
 actor_id uuid NOT NULL REFERENCES app.accounts(id),
 resource_kind text NOT NULL CHECK(resource_kind IN ('document','export')),
 resource_id uuid NOT NULL,
 source_operation_id uuid NOT NULL REFERENCES app.financial_operations(id),
 resource_revision bigint NOT NULL CHECK(resource_revision>=0),
 object_key text NOT NULL,
 sha256 text NOT NULL CHECK(sha256 ~ '^[a-f0-9]{64}$'),
 size bigint NOT NULL CHECK(size BETWEEN 1 AND 16777216),
 created_at timestamptz NOT NULL,
 expires_at timestamptz NOT NULL CHECK(expires_at=created_at+interval '120 seconds'),
 audit_id uuid NOT NULL REFERENCES app.audit_events(id),
 CHECK((resource_kind='document' AND object_key='finance/documents/'||resource_id::text||'.pdf' AND resource_revision>0 AND size<=10485760) OR
 (resource_kind='export' AND object_key='finance/exports/'||resource_id::text||'.csv' AND resource_revision=0))
);
CREATE INDEX finance_download_actor ON app.finance_downloads(actor_id,id);
CREATE INDEX finance_download_source ON app.finance_downloads(source_operation_id);
CREATE INDEX finance_download_audit ON app.finance_downloads(audit_id);
GRANT SELECT,INSERT ON app.finance_downloads TO lawyerbano_runtime;
ALTER TABLE app.finance_downloads ENABLE ROW LEVEL SECURITY;
CREATE POLICY finance_download_backend ON app.finance_downloads TO lawyerbano_runtime USING(true) WITH CHECK(true);
CREATE TRIGGER finance_download_immutable BEFORE UPDATE OR DELETE ON app.finance_downloads FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();
