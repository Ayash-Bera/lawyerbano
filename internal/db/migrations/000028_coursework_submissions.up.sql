ALTER TABLE app.coursework_operations DROP CONSTRAINT coursework_operations_kind_check;
ALTER TABLE app.coursework_operations ADD CONSTRAINT coursework_operations_kind_check CHECK(kind IN (
 'material_create','material_edit','material_publish','material_remove','upload_create','upload_parts','upload_complete','upload_cancel','download_issue',
 'assignment_create','assignment_edit','assignment_publish','assignment_reopen'
));
ALTER TABLE app.coursework_assignment_revisions ADD CONSTRAINT coursework_assignment_finite_marks CHECK(maximum_marks<100000000);
ALTER TABLE app.coursework_operations ADD CONSTRAINT coursework_operation_assignment_identity UNIQUE(id,assignment_id,batch_id,actor_id,kind);

CREATE TABLE app.coursework_assignment_reopens (
 operation_id uuid PRIMARY KEY,
 operation_kind text NOT NULL DEFAULT 'assignment_reopen' CHECK(operation_kind='assignment_reopen'),
 assignment_id uuid NOT NULL,
 batch_id uuid NOT NULL,
 previous_revision bigint NOT NULL,
 revision bigint NOT NULL CHECK(revision=previous_revision+1),
 reason text NOT NULL CHECK(length(btrim(reason)) BETWEEN 1 AND 2000),
 created_by uuid NOT NULL REFERENCES app.accounts(id),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 FOREIGN KEY(operation_id,assignment_id,batch_id,created_by,operation_kind) REFERENCES app.coursework_operations(id,assignment_id,batch_id,actor_id,kind) DEFERRABLE INITIALLY DEFERRED,
 FOREIGN KEY(assignment_id,batch_id,previous_revision) REFERENCES app.coursework_assignment_revisions(assignment_id,batch_id,revision),
 FOREIGN KEY(assignment_id,batch_id,revision) REFERENCES app.coursework_assignment_revisions(assignment_id,batch_id,revision),
 UNIQUE(assignment_id,revision)
);
CREATE INDEX coursework_reopen_actor ON app.coursework_assignment_reopens(created_by);
CREATE INDEX coursework_reopen_previous ON app.coursework_assignment_reopens(assignment_id,batch_id,previous_revision);
CREATE INDEX coursework_reopen_revision ON app.coursework_assignment_reopens(assignment_id,batch_id,revision);
ALTER TABLE app.coursework_assignment_reopens ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.coursework_assignment_reopens FORCE ROW LEVEL SECURITY;
CREATE POLICY coursework_reopens_backend ON app.coursework_assignment_reopens TO lawyerbano_runtime USING(true) WITH CHECK(true);
CREATE POLICY coursework_reopens_owner ON app.coursework_assignment_reopens TO lawyerbano_owner USING(true) WITH CHECK(true);
GRANT SELECT,INSERT ON app.coursework_assignment_reopens TO lawyerbano_runtime;
CREATE TRIGGER coursework_reopens_immutable BEFORE UPDATE OR DELETE ON app.coursework_assignment_reopens FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();
