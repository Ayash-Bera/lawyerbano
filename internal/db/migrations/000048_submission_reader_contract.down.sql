LOCK TABLE app.attachment_uploads,app.attachment_receipts,app.attachment_download_grants,app.coursework_operations,
 app.coursework_submissions,app.coursework_submission_revisions,app.coursework_submission_files IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
 IF EXISTS(SELECT 1 FROM app.coursework_submissions)
 OR EXISTS(SELECT 1 FROM app.coursework_submission_revisions)
 OR EXISTS(SELECT 1 FROM app.coursework_submission_files)
 OR EXISTS(SELECT 1 FROM app.attachment_uploads WHERE assignment_revision IS NOT NULL)
 OR EXISTS(SELECT 1 FROM app.attachment_receipts WHERE assignment_revision IS NOT NULL)
 OR EXISTS(SELECT 1 FROM app.attachment_download_grants WHERE submission_id IS NOT NULL)
 OR EXISTS(SELECT 1 FROM app.coursework_operations WHERE kind='submission_commit') THEN
  RAISE EXCEPTION 'submission schema rollback refused: retained submission provenance requires explicit remediation' USING ERRCODE='23514';
 END IF;
END $$;

ALTER TABLE app.attachment_download_grants
 DROP CONSTRAINT attachment_grant_submission_file,
 DROP CONSTRAINT attachment_grant_closed_scope;
DROP INDEX app.attachment_grant_submission_file;
ALTER TABLE app.attachment_download_grants
 DROP COLUMN submission_id,
 DROP COLUMN submission_revision,
 DROP COLUMN assignment_id,
 DROP COLUMN assignment_revision,
 DROP COLUMN submission_owner_id,
 DROP COLUMN submission_session_generation,
 DROP COLUMN submission_session_hash,
 DROP COLUMN submission_password_reset;

ALTER TABLE app.coursework_submissions DROP CONSTRAINT coursework_submission_head;
DROP TABLE app.coursework_submission_files;
DROP TABLE app.coursework_submission_revisions;
DROP TABLE app.coursework_submissions;
DROP FUNCTION app.check_submission_admission();
DROP FUNCTION app.check_submission_manifest();
DROP FUNCTION app.valid_submission_manifest(uuid,bigint);
DROP FUNCTION app.protect_submission_head();

DROP TRIGGER attachment_submission_revision ON app.attachment_uploads;
DROP FUNCTION app.protect_submission_upload_revision();
ALTER TABLE app.attachment_receipts
 DROP CONSTRAINT attachment_receipt_submission_upload,
 DROP CONSTRAINT attachment_receipt_submission_identity,
 DROP CONSTRAINT attachment_receipt_assignment_revision;
DROP INDEX app.attachment_receipt_submission_upload;
ALTER TABLE app.attachment_receipts DROP COLUMN assignment_revision;
ALTER TABLE app.attachment_uploads
 DROP CONSTRAINT attachment_upload_submission_identity,
 DROP CONSTRAINT attachment_upload_assignment_version,
 DROP CONSTRAINT attachment_upload_assignment_revision;
DROP INDEX app.attachment_upload_assignment_version;
ALTER TABLE app.attachment_uploads DROP COLUMN assignment_revision;

ALTER TABLE app.coursework_operations DROP CONSTRAINT coursework_operations_kind_check;
ALTER TABLE app.coursework_operations ADD CONSTRAINT coursework_operations_kind_check CHECK(kind IN (
 'material_create','material_edit','material_publish','material_remove','upload_create','upload_parts','upload_complete','upload_cancel','download_issue',
 'assignment_create','assignment_edit','assignment_publish','assignment_reopen'
));
