LOCK TABLE app.attachment_uploads,app.attachment_receipts,app.attachment_download_grants,app.coursework_operations IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
 IF EXISTS(SELECT 1 FROM app.attachment_uploads WHERE purpose='submission')
 OR EXISTS(SELECT 1 FROM app.attachment_receipts WHERE purpose='submission') THEN
  RAISE EXCEPTION 'submission schema preflight refused: original assignment revision is unbound; explicit provenance remediation required' USING ERRCODE='23514';
 END IF;
 IF EXISTS(SELECT 1 FROM app.attachment_download_grants WHERE material_id IS NULL OR material_revision IS NULL) THEN
  RAISE EXCEPTION 'submission schema preflight refused: unsupported grant without complete material identity' USING ERRCODE='23514';
 END IF;
END $$;

ALTER TABLE app.coursework_operations DROP CONSTRAINT coursework_operations_kind_check;
ALTER TABLE app.coursework_operations ADD CONSTRAINT coursework_operations_kind_check CHECK(kind IN (
 'material_create','material_edit','material_publish','material_remove','upload_create','upload_parts','upload_complete','upload_cancel','download_issue',
 'assignment_create','assignment_edit','assignment_publish','assignment_reopen','submission_commit'
));

ALTER TABLE app.attachment_uploads
 ADD COLUMN assignment_revision bigint,
 ADD CONSTRAINT attachment_upload_assignment_revision CHECK(
  (purpose='submission' AND assignment_revision IS NOT NULL AND assignment_revision>0)
  OR (purpose='material' AND assignment_revision IS NULL)),
 ADD CONSTRAINT attachment_upload_assignment_version FOREIGN KEY(assignment_id,batch_id,assignment_revision)
  REFERENCES app.coursework_assignment_revisions(assignment_id,batch_id,revision),
 ADD CONSTRAINT attachment_upload_submission_identity UNIQUE(id,assignment_id,batch_id,owner_id,assignment_revision);
CREATE INDEX attachment_upload_assignment_version ON app.attachment_uploads(assignment_id,batch_id,assignment_revision);

ALTER TABLE app.attachment_receipts
 ADD COLUMN assignment_revision bigint,
 ADD CONSTRAINT attachment_receipt_assignment_revision CHECK(
  (purpose='submission' AND assignment_revision IS NOT NULL AND assignment_revision>0)
  OR (purpose='material' AND assignment_revision IS NULL)),
 ADD CONSTRAINT attachment_receipt_submission_upload FOREIGN KEY(upload_id,assignment_id,batch_id,owner_id,assignment_revision)
  REFERENCES app.attachment_uploads(id,assignment_id,batch_id,owner_id,assignment_revision),
 ADD CONSTRAINT attachment_receipt_submission_identity UNIQUE(id,assignment_id,batch_id,owner_id,assignment_revision);
CREATE INDEX attachment_receipt_submission_upload ON app.attachment_receipts(upload_id,assignment_id,batch_id,owner_id,assignment_revision);

CREATE FUNCTION app.protect_submission_upload_revision() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF NEW.assignment_revision IS DISTINCT FROM OLD.assignment_revision THEN
  RAISE EXCEPTION 'submission upload revision is immutable' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION app.protect_submission_upload_revision() FROM PUBLIC,lawyerbano_runtime;
CREATE TRIGGER attachment_submission_revision BEFORE UPDATE ON app.attachment_uploads FOR EACH ROW EXECUTE FUNCTION app.protect_submission_upload_revision();

CREATE TABLE app.coursework_submissions (
 id uuid PRIMARY KEY,
 assignment_id uuid NOT NULL,
 batch_id uuid NOT NULL,
 owner_id uuid NOT NULL REFERENCES app.accounts(id),
 revision bigint NOT NULL CHECK(revision>0),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 FOREIGN KEY(assignment_id,batch_id) REFERENCES app.coursework_assignments(id,batch_id),
 UNIQUE(assignment_id,owner_id),
 UNIQUE(id,assignment_id,batch_id,owner_id)
);
CREATE INDEX coursework_submission_batch ON app.coursework_submissions(batch_id,id);
CREATE INDEX coursework_submission_owner ON app.coursework_submissions(owner_id,id);

CREATE TABLE app.coursework_submission_revisions (
 submission_id uuid NOT NULL,
 revision bigint NOT NULL CHECK(revision>0),
 assignment_id uuid NOT NULL,
 batch_id uuid NOT NULL,
 owner_id uuid NOT NULL,
 assignment_revision bigint NOT NULL CHECK(assignment_revision>0),
 operation_id uuid NOT NULL UNIQUE,
 operation_kind text NOT NULL DEFAULT 'submission_commit' CHECK(operation_kind='submission_commit'),
 file_count integer NOT NULL CHECK(file_count BETWEEN 1 AND 20),
 byte_length bigint NOT NULL CHECK(byte_length BETWEEN 1 AND 524288000),
 received_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(submission_id,revision),
 UNIQUE(submission_id,revision,assignment_id,batch_id,owner_id,assignment_revision),
 FOREIGN KEY(submission_id,assignment_id,batch_id,owner_id) REFERENCES app.coursework_submissions(id,assignment_id,batch_id,owner_id),
 FOREIGN KEY(assignment_id,batch_id,assignment_revision) REFERENCES app.coursework_assignment_revisions(assignment_id,batch_id,revision),
 FOREIGN KEY(operation_id,assignment_id,batch_id,owner_id,operation_kind)
  REFERENCES app.coursework_operations(id,assignment_id,batch_id,actor_id,kind) DEFERRABLE INITIALLY DEFERRED
);
CREATE INDEX coursework_submission_revision_assignment ON app.coursework_submission_revisions(assignment_id,batch_id,assignment_revision);
CREATE INDEX coursework_submission_revision_operation ON app.coursework_submission_revisions(operation_id,assignment_id,batch_id,owner_id,operation_kind);
ALTER TABLE app.coursework_submissions ADD CONSTRAINT coursework_submission_head FOREIGN KEY(id,revision)
 REFERENCES app.coursework_submission_revisions(submission_id,revision) DEFERRABLE INITIALLY DEFERRED;

CREATE TABLE app.coursework_submission_files (
 submission_id uuid NOT NULL,
 revision bigint NOT NULL,
 assignment_id uuid NOT NULL,
 batch_id uuid NOT NULL,
 owner_id uuid NOT NULL,
 assignment_revision bigint NOT NULL,
 position integer NOT NULL CHECK(position BETWEEN 1 AND 20),
 receipt_id uuid NOT NULL,
 PRIMARY KEY(submission_id,revision,receipt_id),
 UNIQUE(submission_id,revision,position),
 UNIQUE(submission_id,revision,receipt_id,assignment_id,batch_id,owner_id,assignment_revision),
 FOREIGN KEY(submission_id,revision,assignment_id,batch_id,owner_id,assignment_revision)
  REFERENCES app.coursework_submission_revisions(submission_id,revision,assignment_id,batch_id,owner_id,assignment_revision),
 FOREIGN KEY(receipt_id,assignment_id,batch_id,owner_id,assignment_revision)
  REFERENCES app.attachment_receipts(id,assignment_id,batch_id,owner_id,assignment_revision)
);
CREATE INDEX coursework_submission_file_receipt ON app.coursework_submission_files(receipt_id,assignment_id,batch_id,owner_id,assignment_revision);

ALTER TABLE app.attachment_download_grants
 ADD COLUMN submission_id uuid,
 ADD COLUMN submission_revision bigint,
 ADD COLUMN assignment_id uuid,
 ADD COLUMN assignment_revision bigint,
 ADD COLUMN submission_owner_id uuid,
 ADD COLUMN submission_session_generation bigint,
 ADD COLUMN submission_session_hash bytea,
 ADD COLUMN submission_password_reset text,
 ADD CONSTRAINT attachment_grant_closed_scope CHECK(
  (material_id IS NOT NULL AND material_revision IS NOT NULL
   AND submission_id IS NULL AND submission_revision IS NULL AND assignment_id IS NULL AND assignment_revision IS NULL
   AND submission_owner_id IS NULL AND submission_session_generation IS NULL AND submission_session_hash IS NULL AND submission_password_reset IS NULL)
  OR (material_id IS NULL AND material_revision IS NULL
   AND submission_id IS NOT NULL AND submission_revision IS NOT NULL AND submission_revision>0
   AND assignment_id IS NOT NULL AND assignment_revision IS NOT NULL AND assignment_revision>0
   AND submission_owner_id IS NOT NULL AND submission_session_generation IS NOT NULL AND submission_session_generation>0
   AND submission_session_hash IS NOT NULL AND octet_length(submission_session_hash)=32 AND submission_password_reset IS NOT NULL)
 ),
 ADD CONSTRAINT attachment_grant_submission_file FOREIGN KEY(submission_id,submission_revision,receipt_id,assignment_id,batch_id,submission_owner_id,assignment_revision)
  REFERENCES app.coursework_submission_files(submission_id,revision,receipt_id,assignment_id,batch_id,owner_id,assignment_revision);
CREATE INDEX attachment_grant_submission_file ON app.attachment_download_grants(submission_id,submission_revision,receipt_id,assignment_id,batch_id,submission_owner_id,assignment_revision) WHERE submission_id IS NOT NULL;

CREATE FUNCTION app.protect_submission_head() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF TG_OP='INSERT' THEN
  IF NEW.revision<>1 THEN
   RAISE EXCEPTION 'submission head must start at revision one' USING ERRCODE='23514';
  END IF;
 ELSIF ROW(NEW.id,NEW.assignment_id,NEW.batch_id,NEW.owner_id,NEW.created_at)
  IS DISTINCT FROM ROW(OLD.id,OLD.assignment_id,OLD.batch_id,OLD.owner_id,OLD.created_at) OR NEW.revision<>OLD.revision+1 THEN
  RAISE EXCEPTION 'invalid submission head transition' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION app.protect_submission_head() FROM PUBLIC,lawyerbano_runtime;
CREATE TRIGGER coursework_submission_head_identity BEFORE INSERT OR UPDATE ON app.coursework_submissions FOR EACH ROW EXECUTE FUNCTION app.protect_submission_head();

-- Retained evidence is checked against its original window, never today's clock.
CREATE FUNCTION app.valid_submission_manifest(target uuid,target_revision bigint) RETURNS boolean
LANGUAGE sql SET search_path=pg_catalog AS $$
 SELECT EXISTS(
  SELECT 1 FROM app.coursework_submission_revisions m
  JOIN app.coursework_assignment_revisions a ON (a.assignment_id,a.batch_id,a.revision)=(m.assignment_id,m.batch_id,m.assignment_revision)
  JOIN app.coursework_operations o ON (o.id,o.assignment_id,o.batch_id,o.actor_id,o.kind)=(m.operation_id,m.assignment_id,m.batch_id,m.owner_id,m.operation_kind)
  JOIN LATERAL (
   SELECT count(*) AS n,coalesce(sum(r.byte_length),0) AS total,min(f.position) AS first_position,max(f.position) AS last_position,
    bool_and(r.received_at>=a.opens_at AND r.received_at<a.due_at AND r.received_at<=m.received_at AND r.byte_length<=104857600) AS in_window
   FROM app.coursework_submission_files f
   JOIN app.attachment_receipts r ON (r.id,r.assignment_id,r.batch_id,r.owner_id,r.assignment_revision)=(f.receipt_id,f.assignment_id,f.batch_id,f.owner_id,f.assignment_revision)
   WHERE (f.submission_id,f.revision)=(m.submission_id,m.revision)
  ) files ON true
  WHERE (m.submission_id,m.revision)=(target,target_revision) AND a.published
   AND files.n=m.file_count AND files.total=m.byte_length AND files.first_position=1 AND files.last_position=m.file_count AND files.in_window IS TRUE
   AND m.received_at>=a.opens_at AND m.received_at<a.due_at
   AND o.created_at>=a.opens_at AND o.created_at<a.due_at
 );
$$;
REVOKE ALL ON FUNCTION app.valid_submission_manifest(uuid,bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.valid_submission_manifest(uuid,bigint) TO lawyerbano_runtime;

CREATE FUNCTION app.check_submission_manifest() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF NOT app.valid_submission_manifest(NEW.submission_id,NEW.revision) THEN
  RAISE EXCEPTION 'invalid original submission manifest' USING ERRCODE='23514';
 END IF;
 RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION app.check_submission_manifest() FROM PUBLIC,lawyerbano_runtime;

-- Every insertion still passes live admission; no restore bypass is installed.
CREATE FUNCTION app.check_submission_admission() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
DECLARE opens timestamptz; due timestamptz; current_revision bigint; assignment_revision bigint; pinned_revision bigint;
BEGIN
 SELECT a.opens_at,a.due_at,s.revision,h.revision,m.assignment_revision
 INTO opens,due,current_revision,assignment_revision,pinned_revision
 FROM app.coursework_submission_revisions m
 JOIN app.coursework_assignment_revisions a ON (a.assignment_id,a.batch_id,a.revision)=(m.assignment_id,m.batch_id,m.assignment_revision)
 JOIN app.coursework_assignments h ON (h.id,h.batch_id)=(m.assignment_id,m.batch_id)
 JOIN app.coursework_submissions s ON (s.id,s.assignment_id,s.batch_id,s.owner_id)=(m.submission_id,m.assignment_id,m.batch_id,m.owner_id)
 WHERE (m.submission_id,m.revision)=(NEW.submission_id,NEW.revision) FOR SHARE OF h,s;
 IF NOT FOUND OR current_revision<>NEW.revision OR assignment_revision<>pinned_revision
  OR clock_timestamp()<opens OR clock_timestamp()>=due THEN
  RAISE EXCEPTION 'submission admission closed or stale revision' USING ERRCODE='23514';
 END IF;
 RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION app.check_submission_admission() FROM PUBLIC,lawyerbano_runtime;
CREATE CONSTRAINT TRIGGER coursework_submission_manifest_complete AFTER INSERT ON app.coursework_submission_revisions DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION app.check_submission_manifest();
CREATE CONSTRAINT TRIGGER coursework_submission_file_complete AFTER INSERT ON app.coursework_submission_files DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION app.check_submission_manifest();
CREATE CONSTRAINT TRIGGER coursework_submission_manifest_admission AFTER INSERT ON app.coursework_submission_revisions DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION app.check_submission_admission();
CREATE CONSTRAINT TRIGGER coursework_submission_file_admission AFTER INSERT ON app.coursework_submission_files DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION app.check_submission_admission();

ALTER TABLE app.coursework_submissions ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.coursework_submissions FORCE ROW LEVEL SECURITY;
ALTER TABLE app.coursework_submission_revisions ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.coursework_submission_revisions FORCE ROW LEVEL SECURITY;
ALTER TABLE app.coursework_submission_files ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.coursework_submission_files FORCE ROW LEVEL SECURITY;
CREATE POLICY coursework_submissions_backend ON app.coursework_submissions TO lawyerbano_runtime USING(true) WITH CHECK(true);
CREATE POLICY coursework_submissions_owner ON app.coursework_submissions TO lawyerbano_owner USING(true) WITH CHECK(true);
CREATE POLICY coursework_submission_revisions_backend ON app.coursework_submission_revisions TO lawyerbano_runtime USING(true) WITH CHECK(true);
CREATE POLICY coursework_submission_revisions_owner ON app.coursework_submission_revisions TO lawyerbano_owner USING(true) WITH CHECK(true);
CREATE POLICY coursework_submission_files_backend ON app.coursework_submission_files TO lawyerbano_runtime USING(true) WITH CHECK(true);
CREATE POLICY coursework_submission_files_owner ON app.coursework_submission_files TO lawyerbano_owner USING(true) WITH CHECK(true);
REVOKE ALL ON app.coursework_submissions,app.coursework_submission_revisions,app.coursework_submission_files FROM PUBLIC,lawyerbano_runtime;
GRANT SELECT,INSERT ON app.coursework_submissions,app.coursework_submission_revisions,app.coursework_submission_files TO lawyerbano_runtime;
GRANT UPDATE(revision) ON app.coursework_submissions TO lawyerbano_runtime;
CREATE TRIGGER coursework_submission_revision_immutable BEFORE UPDATE OR DELETE ON app.coursework_submission_revisions FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();
CREATE TRIGGER coursework_submission_file_immutable BEFORE UPDATE OR DELETE ON app.coursework_submission_files FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();
