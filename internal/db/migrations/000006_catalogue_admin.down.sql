DROP VIEW app.public_batches,app.public_courses;
ALTER TABLE app.batches DROP COLUMN price_version_id,DROP COLUMN policy_version_id,DROP COLUMN change_operation_id,DROP COLUMN revision,DROP COLUMN schedule_disclosure,DROP COLUMN schedule_approval_ref,DROP COLUMN has_held_classes;
ALTER TABLE app.courses DROP COLUMN content_approval_ref,DROP COLUMN revision,DROP COLUMN ever_published,DROP COLUMN change_operation_id;
DROP TABLE app.instructor_assignments,app.catalog_policy_versions,app.catalog_price_versions;
DROP FUNCTION app.immutable_catalog_version();
DROP POLICY course_backend ON app.courses;
DROP POLICY batch_backend ON app.batches;
REVOKE SELECT,INSERT,UPDATE ON app.courses,app.batches FROM lawyerbano_runtime;
CREATE VIEW app.public_courses WITH (security_barrier=true) AS SELECT id,slug,title,summary,description,image_url FROM app.courses WHERE published;
CREATE VIEW app.public_batches WITH (security_barrier=true) AS
 SELECT b.id,b.course_id,b.title,b.starts_at,b.ends_at,b.sales_close_at,b.price_paise,b.currency,b.tax_inclusive,b.access_years,b.instructor_names
 FROM app.batches b JOIN app.courses c ON c.id=b.course_id
 WHERE c.published AND b.published AND b.sales_open_at<=now() AND b.sales_close_at>now() AND b.starts_at>now();
GRANT SELECT ON app.public_courses,app.public_batches TO lawyerbano_runtime;
