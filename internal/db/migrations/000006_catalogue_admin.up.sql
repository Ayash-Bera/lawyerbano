ALTER TABLE app.courses
 ADD COLUMN content_approval_ref text NOT NULL DEFAULT '' CHECK(length(content_approval_ref)<=500),
 ADD COLUMN revision bigint NOT NULL DEFAULT 1 CHECK(revision>0),
 ADD COLUMN ever_published boolean NOT NULL DEFAULT false,
 ADD COLUMN change_operation_id uuid REFERENCES app.security_operations(id);
UPDATE app.courses SET ever_published=published;
ALTER TABLE app.batches
 ADD COLUMN revision bigint NOT NULL DEFAULT 1 CHECK(revision>0),
 ADD COLUMN schedule_disclosure text NOT NULL DEFAULT '' CHECK(length(schedule_disclosure)<=4000),
 ADD COLUMN schedule_approval_ref text NOT NULL DEFAULT '' CHECK(length(schedule_approval_ref)<=500),
 ADD COLUMN has_held_classes boolean NOT NULL DEFAULT false,
 ADD COLUMN price_version_id uuid,
 ADD COLUMN policy_version_id uuid,
 ADD COLUMN change_operation_id uuid REFERENCES app.security_operations(id),
 ADD UNIQUE(id,course_id);
ALTER TABLE app.batches ALTER COLUMN price_paise SET DEFAULT 1;
CREATE TABLE app.catalog_policy_versions (
 id uuid PRIMARY KEY REFERENCES app.security_operations(id),course_id uuid NOT NULL REFERENCES app.courses(id),
 terms text NOT NULL CHECK(length(terms) BETWEEN 1 AND 20000),
 approval_ref text NOT NULL CHECK(length(approval_ref)<=500),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 UNIQUE(id,course_id)
);
CREATE INDEX policy_course ON app.catalog_policy_versions(course_id,id);
CREATE TABLE app.catalog_price_versions (
 id uuid PRIMARY KEY REFERENCES app.security_operations(id),batch_id uuid NOT NULL REFERENCES app.batches(id),
 total_paise bigint NOT NULL CHECK(total_paise BETWEEN 1 AND 9000000000000000),
 currency text NOT NULL CHECK(currency='INR'),tax_inclusive boolean NOT NULL CHECK(tax_inclusive),
 tax_approval_ref text NOT NULL CHECK(length(tax_approval_ref)<=500),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 UNIQUE(id,batch_id)
);
CREATE INDEX price_batch ON app.catalog_price_versions(batch_id,id);
ALTER TABLE app.batches
 ADD FOREIGN KEY(price_version_id,id) REFERENCES app.catalog_price_versions(id,batch_id),
 ADD FOREIGN KEY(policy_version_id,course_id) REFERENCES app.catalog_policy_versions(id,course_id);
CREATE TABLE app.instructor_assignments (
 id uuid PRIMARY KEY,course_id uuid NOT NULL REFERENCES app.courses(id),
 batch_id uuid,account_id uuid NOT NULL REFERENCES app.accounts(id),
 grantor_id uuid NOT NULL REFERENCES app.accounts(id),
 starts_at timestamptz NOT NULL,expires_at timestamptz,revoked_at timestamptz,
 operation_id uuid NOT NULL REFERENCES app.security_operations(id),
 FOREIGN KEY(batch_id,course_id) REFERENCES app.batches(id,course_id),
 CHECK(expires_at IS NULL OR expires_at>starts_at)
);
CREATE INDEX instructor_assignment_course ON app.instructor_assignments(course_id,batch_id);
CREATE INDEX instructor_assignment_account ON app.instructor_assignments(account_id,course_id) WHERE revoked_at IS NULL;
CREATE INDEX instructor_assignment_batch ON app.instructor_assignments(batch_id) WHERE batch_id IS NOT NULL;

CREATE FUNCTION app.immutable_catalog_version() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN RAISE EXCEPTION 'catalogue versions are immutable' USING ERRCODE='55000'; END;
$$;
REVOKE ALL ON FUNCTION app.immutable_catalog_version() FROM PUBLIC;
CREATE TRIGGER policy_immutable BEFORE UPDATE OR DELETE ON app.catalog_policy_versions FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();
CREATE TRIGGER price_immutable BEFORE UPDATE OR DELETE ON app.catalog_price_versions FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();

GRANT SELECT,INSERT,UPDATE ON app.courses,app.batches,app.instructor_assignments TO lawyerbano_runtime;
GRANT SELECT,INSERT ON app.catalog_policy_versions,app.catalog_price_versions TO lawyerbano_runtime;
CREATE POLICY course_backend ON app.courses TO lawyerbano_runtime USING(true) WITH CHECK(true);
CREATE POLICY batch_backend ON app.batches TO lawyerbano_runtime USING(true) WITH CHECK(true);
ALTER TABLE app.catalog_policy_versions ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.catalog_price_versions ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.instructor_assignments ENABLE ROW LEVEL SECURITY;
CREATE POLICY policy_backend ON app.catalog_policy_versions TO lawyerbano_runtime USING(true) WITH CHECK(true);
CREATE POLICY price_backend ON app.catalog_price_versions TO lawyerbano_runtime USING(true) WITH CHECK(true);
CREATE POLICY assignment_backend ON app.instructor_assignments TO lawyerbano_runtime USING(true) WITH CHECK(true);

CREATE OR REPLACE VIEW app.public_courses WITH (security_barrier=true) AS
 SELECT id,slug,title,summary,description,image_url FROM app.courses c
 WHERE published AND content_approval_ref<>''
 AND (change_operation_id IS NULL OR EXISTS(SELECT 1 FROM app.security_operations o WHERE o.id=c.change_operation_id AND o.state='confirmed'));
CREATE OR REPLACE VIEW app.public_batches WITH (security_barrier=true) AS
 SELECT b.id,b.course_id,b.title,b.starts_at,b.ends_at,b.sales_close_at,
 p.total_paise AS price_paise,p.currency,p.tax_inclusive,b.access_years,
 ARRAY(SELECT DISTINCT a.name FROM app.instructor_assignments i JOIN app.accounts a ON a.id=i.account_id
  JOIN app.security_operations o ON o.id=i.operation_id AND o.state='confirmed'
  WHERE i.course_id=b.course_id AND (i.batch_id IS NULL OR i.batch_id=b.id)
  AND i.revoked_at IS NULL AND i.starts_at<=b.starts_at AND (i.expires_at IS NULL OR i.expires_at>b.starts_at)
  AND a.role='instructor' AND NOT a.blocked AND a.security_pending IS NULL ORDER BY a.name) AS instructor_names,
 b.price_version_id,b.policy_version_id,v.terms AS refund_terms,b.schedule_disclosure
 FROM app.batches b JOIN app.public_courses c ON c.id=b.course_id
 JOIN app.catalog_price_versions p ON p.id=b.price_version_id AND p.batch_id=b.id AND p.tax_approval_ref<>''
 JOIN app.security_operations po ON po.id=p.id AND po.state='confirmed'
 JOIN app.catalog_policy_versions v ON v.id=b.policy_version_id AND v.course_id=b.course_id AND v.approval_ref<>''
 JOIN app.security_operations vo ON vo.id=v.id AND vo.state='confirmed'
 WHERE b.published AND b.sales_open_at<=now() AND b.sales_close_at>now() AND b.sales_close_at<=b.starts_at AND b.starts_at>now()
 AND b.schedule_disclosure<>'' AND b.schedule_approval_ref<>'' AND NOT b.has_held_classes
 AND (b.change_operation_id IS NULL OR EXISTS(SELECT 1 FROM app.security_operations o WHERE o.id=b.change_operation_id AND o.state='confirmed'))
 AND EXISTS(SELECT 1 FROM app.instructor_assignments i JOIN app.accounts a ON a.id=i.account_id
  JOIN app.security_operations o ON o.id=i.operation_id AND o.state='confirmed'
  WHERE i.course_id=b.course_id AND (i.batch_id IS NULL OR i.batch_id=b.id)
  AND i.revoked_at IS NULL AND i.starts_at<=b.starts_at AND (i.expires_at IS NULL OR i.expires_at>b.starts_at)
  AND a.role='instructor' AND NOT a.blocked AND a.security_pending IS NULL);
