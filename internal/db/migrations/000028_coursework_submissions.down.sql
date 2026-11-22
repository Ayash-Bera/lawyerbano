DROP TABLE app.coursework_assignment_reopens;
ALTER TABLE app.coursework_operations DROP CONSTRAINT coursework_operation_assignment_identity;
ALTER TABLE app.coursework_assignment_revisions DROP CONSTRAINT coursework_assignment_finite_marks;
ALTER TABLE app.coursework_operations DROP CONSTRAINT coursework_operations_kind_check;
ALTER TABLE app.coursework_operations ADD CONSTRAINT coursework_operations_kind_check CHECK(kind IN (
 'material_create','material_edit','material_publish','material_remove','upload_create','upload_parts','upload_complete','upload_cancel','download_issue'
));
