CREATE TABLE app.coursework_materials (
 id uuid PRIMARY KEY,
 course_id uuid NOT NULL,
 batch_id uuid NOT NULL,
 created_by uuid NOT NULL REFERENCES app.accounts(id),
 revision bigint NOT NULL CHECK(revision>0),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 FOREIGN KEY(batch_id,course_id) REFERENCES app.batches(id,course_id),
 UNIQUE(id,batch_id)
);
CREATE INDEX coursework_material_batch ON app.coursework_materials(batch_id,id);
CREATE INDEX coursework_material_creator ON app.coursework_materials(created_by,id);
CREATE TABLE app.coursework_material_revisions (
 material_id uuid NOT NULL,
 batch_id uuid NOT NULL,
 revision bigint NOT NULL CHECK(revision>0),
 title text NOT NULL CHECK(length(title) BETWEEN 1 AND 200),
 description text NOT NULL CHECK(length(description)<=20000),
 published boolean NOT NULL DEFAULT false,
 created_by uuid NOT NULL REFERENCES app.accounts(id),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(material_id,revision),
 UNIQUE(material_id,batch_id,revision),
 FOREIGN KEY(material_id,batch_id) REFERENCES app.coursework_materials(id,batch_id)
);
CREATE INDEX coursework_material_revision_author ON app.coursework_material_revisions(created_by);
ALTER TABLE app.coursework_materials ADD FOREIGN KEY(id,batch_id,revision)
 REFERENCES app.coursework_material_revisions(material_id,batch_id,revision) DEFERRABLE INITIALLY DEFERRED;

CREATE TABLE app.coursework_assignments (
 id uuid PRIMARY KEY,
 course_id uuid NOT NULL,
 batch_id uuid NOT NULL,
 created_by uuid NOT NULL REFERENCES app.accounts(id),
 revision bigint NOT NULL CHECK(revision>0),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 FOREIGN KEY(batch_id,course_id) REFERENCES app.batches(id,course_id),
 UNIQUE(id,batch_id)
);
CREATE INDEX coursework_assignment_batch ON app.coursework_assignments(batch_id,id);
CREATE INDEX coursework_assignment_author ON app.coursework_assignments(created_by);
CREATE TABLE app.coursework_assignment_revisions (
 assignment_id uuid NOT NULL,
 batch_id uuid NOT NULL,
 revision bigint NOT NULL CHECK(revision>0),
 title text NOT NULL CHECK(length(title) BETWEEN 1 AND 200),
 instructions text NOT NULL CHECK(length(instructions) BETWEEN 1 AND 20000),
 opens_at timestamptz NOT NULL,
 due_at timestamptz NOT NULL,
 maximum_marks numeric(12,4) NOT NULL CHECK(maximum_marks>0),
 published boolean NOT NULL DEFAULT false,
 created_by uuid NOT NULL REFERENCES app.accounts(id),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(assignment_id,revision),
 UNIQUE(assignment_id,batch_id,revision),
 FOREIGN KEY(assignment_id,batch_id) REFERENCES app.coursework_assignments(id,batch_id),
 CHECK(opens_at<due_at)
);
CREATE INDEX coursework_assignment_revision_author ON app.coursework_assignment_revisions(created_by);
ALTER TABLE app.coursework_assignments ADD FOREIGN KEY(id,batch_id,revision)
 REFERENCES app.coursework_assignment_revisions(assignment_id,batch_id,revision) DEFERRABLE INITIALLY DEFERRED;

CREATE TABLE app.coursework_operations (
 id uuid PRIMARY KEY,
 actor_id uuid NOT NULL REFERENCES app.accounts(id),
 session_id uuid NOT NULL REFERENCES app.identity_sessions(id),
 kind text NOT NULL CHECK(kind IN ('material_create','material_edit','material_publish','upload_create','upload_parts','upload_complete','upload_cancel','download_issue')),
 batch_id uuid NOT NULL REFERENCES app.batches(id),
 material_id uuid,
 assignment_id uuid,
 request_hash bytea NOT NULL CHECK(octet_length(request_hash)=32),
 result_body jsonb NOT NULL CHECK(jsonb_typeof(result_body)='object'),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 FOREIGN KEY(material_id,batch_id) REFERENCES app.coursework_materials(id,batch_id) DEFERRABLE INITIALLY DEFERRED,
 FOREIGN KEY(assignment_id,batch_id) REFERENCES app.coursework_assignments(id,batch_id) DEFERRABLE INITIALLY DEFERRED,
 CHECK(num_nonnulls(material_id,assignment_id)=1)
);
CREATE INDEX coursework_operation_actor ON app.coursework_operations(actor_id,id);
CREATE INDEX coursework_operation_session ON app.coursework_operations(session_id);
CREATE INDEX coursework_operation_material ON app.coursework_operations(material_id,batch_id);
CREATE INDEX coursework_operation_assignment ON app.coursework_operations(assignment_id,batch_id);
CREATE INDEX coursework_operation_batch ON app.coursework_operations(batch_id);

CREATE TABLE app.attachment_uploads (
 id uuid PRIMARY KEY,
 owner_id uuid NOT NULL REFERENCES app.accounts(id),
 session_id uuid NOT NULL REFERENCES app.identity_sessions(id),
 batch_id uuid NOT NULL REFERENCES app.batches(id),
 material_id uuid,
 assignment_id uuid,
 purpose text NOT NULL CHECK(purpose IN ('material','submission')),
 filename text NOT NULL CHECK(length(filename) BETWEEN 1 AND 255),
 expected_bytes bigint NOT NULL CHECK(expected_bytes>0),
 state text NOT NULL DEFAULT 'initiated' CHECK(state IN ('initiated','uploading','finalizing','quarantined','scanning','released','blocked','inspection_required','scan_error','expired','canceled','uncertain')),
 revision bigint NOT NULL DEFAULT 1 CHECK(revision>0),
 multipart_id text,
 expires_at timestamptz NOT NULL,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 FOREIGN KEY(material_id,batch_id) REFERENCES app.coursework_materials(id,batch_id),
 FOREIGN KEY(assignment_id,batch_id) REFERENCES app.coursework_assignments(id,batch_id),
 CHECK((purpose='material' AND material_id IS NOT NULL AND assignment_id IS NULL AND expected_bytes<=262144000)
    OR (purpose='submission' AND assignment_id IS NOT NULL AND material_id IS NULL AND expected_bytes<=104857600)),
 CHECK(expires_at>created_at),
 UNIQUE(id,material_id,batch_id,owner_id,purpose),
 UNIQUE(id,assignment_id,batch_id,owner_id,purpose),
 UNIQUE(id,expected_bytes)
);
CREATE INDEX attachment_upload_owner ON app.attachment_uploads(owner_id,state,expires_at);
CREATE INDEX attachment_upload_session ON app.attachment_uploads(session_id);
CREATE INDEX attachment_upload_batch ON app.attachment_uploads(batch_id,state);
CREATE INDEX attachment_upload_material ON app.attachment_uploads(material_id,batch_id);
CREATE INDEX attachment_upload_assignment ON app.attachment_uploads(assignment_id,batch_id);
CREATE TABLE app.attachment_parts (
 upload_id uuid NOT NULL REFERENCES app.attachment_uploads(id),
 part_number integer NOT NULL CHECK(part_number BETWEEN 1 AND 50),
 byte_length bigint NOT NULL CHECK(byte_length BETWEEN 1 AND 8388608),
 etag text CHECK(length(etag) BETWEEN 1 AND 256),
 PRIMARY KEY(upload_id,part_number)
);
CREATE TABLE app.attachment_work (
 id uuid PRIMARY KEY,
 upload_id uuid NOT NULL REFERENCES app.attachment_uploads(id),
 kind text NOT NULL CHECK(kind IN ('attachment_finalize','attachment_scan','attachment_cleanup')),
 phase text NOT NULL CHECK(phase IN ('initiate','complete','freeze','scan','cleanup')),
 operation_generation bigint NOT NULL DEFAULT 1 CHECK(operation_generation>0),
 expected_revision bigint NOT NULL CHECK(expected_revision>0),
 state text NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','running','uncertain','complete','held')),
 source_etag text,
 source_version text NOT NULL DEFAULT '',
 prepared_hash bytea CHECK(octet_length(prepared_hash)=32),
 message_id bigint UNIQUE,
 read_count integer NOT NULL DEFAULT 0 CHECK(read_count BETWEEN 0 AND 5),
 lease_generation bigint NOT NULL DEFAULT 0 CHECK(lease_generation>=0),
 lease_until timestamptz,
 completed_at timestamptz,
 reason text NOT NULL DEFAULT '' CHECK(length(reason)<=100),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 UNIQUE(upload_id,kind,operation_generation),
 CHECK(message_id IS NULL OR message_id>0),
 CHECK((kind='attachment_finalize' AND phase IN ('initiate','complete','freeze')) OR (kind='attachment_scan' AND phase='scan') OR (kind='attachment_cleanup' AND phase='cleanup')),
 CHECK(source_etag IS NULL OR (phase='freeze' AND length(source_etag) BETWEEN 1 AND 256)),
 CHECK(source_etag IS NOT NULL OR source_version=''),
 CHECK(prepared_hash IS NULL OR (phase='freeze' AND source_etag IS NOT NULL))
);
CREATE INDEX attachment_work_upload ON app.attachment_work(upload_id,id);
CREATE INDEX attachment_work_pending ON app.attachment_work(state,created_at) WHERE completed_at IS NULL;

CREATE FUNCTION app.protect_attachment_work() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog,app AS $$
BEGIN
 IF TG_OP='INSERT' THEN
  IF NEW.state<>'pending' OR NEW.phase='freeze' OR NEW.source_etag IS NOT NULL OR NEW.source_version<>'' OR NEW.prepared_hash IS NOT NULL OR NEW.message_id IS NOT NULL OR NEW.read_count<>0 OR NEW.lease_generation<>0 OR NEW.lease_until IS NOT NULL OR NEW.completed_at IS NOT NULL THEN
   RAISE EXCEPTION 'attachment work must start unprepared' USING ERRCODE='23514';
  END IF;
  RETURN NEW;
 END IF;
 IF ROW(NEW.id,NEW.upload_id,NEW.kind,NEW.operation_generation,NEW.expected_revision,NEW.created_at) IS DISTINCT FROM ROW(OLD.id,OLD.upload_id,OLD.kind,OLD.operation_generation,OLD.expected_revision,OLD.created_at)
 OR (OLD.message_id IS NOT NULL AND NEW.message_id IS DISTINCT FROM OLD.message_id)
 OR (OLD.source_etag IS NOT NULL AND ROW(NEW.source_etag,NEW.source_version) IS DISTINCT FROM ROW(OLD.source_etag,OLD.source_version))
 OR (OLD.prepared_hash IS NOT NULL AND NEW.prepared_hash IS DISTINCT FROM OLD.prepared_hash)
 OR (OLD.completed_at IS NOT NULL AND NEW.completed_at IS DISTINCT FROM OLD.completed_at) THEN
  RAISE EXCEPTION 'attachment work provenance is immutable' USING ERRCODE='23514';
 END IF;
 IF NEW.phase<>OLD.phase AND NOT (OLD.phase='complete' AND NEW.phase='freeze' AND OLD.state='running' AND NEW.state='running' AND NEW.source_etag IS NOT NULL) THEN
  RAISE EXCEPTION 'invalid attachment phase transition' USING ERRCODE='23514';
 END IF;
 IF NEW.state<>OLD.state AND NOT ((OLD.state='pending' AND NEW.state IN ('running','held')) OR (OLD.state='running' AND NEW.state IN ('uncertain','complete','held')) OR (OLD.state='uncertain' AND NEW.state IN ('running','complete','held'))) THEN
  RAISE EXCEPTION 'invalid attachment work transition' USING ERRCODE='23514';
 END IF;
 IF ROW(NEW.phase,NEW.source_etag,NEW.source_version,NEW.prepared_hash,NEW.reason) IS DISTINCT FROM ROW(OLD.phase,OLD.source_etag,OLD.source_version,OLD.prepared_hash,OLD.reason)
 OR (NEW.state<>OLD.state AND OLD.state IN ('running','uncertain')) THEN
  IF OLD.state NOT IN ('running','uncertain') OR OLD.lease_until IS NULL OR OLD.lease_until<=clock_timestamp() THEN
   RAISE EXCEPTION 'attachment work lease is not current' USING ERRCODE='23514';
  END IF;
 END IF;
 IF NEW.read_count<OLD.read_count OR NEW.read_count>OLD.read_count+1 OR NEW.lease_generation<OLD.lease_generation OR NEW.lease_generation>OLD.lease_generation+1
 OR ((NEW.read_count<>OLD.read_count)<>(NEW.lease_generation<>OLD.lease_generation)) THEN
  RAISE EXCEPTION 'invalid attachment lease generation' USING ERRCODE='23514';
 END IF;
 IF NEW.completed_at IS NOT NULL AND NEW.state NOT IN ('complete','held') THEN
  RAISE EXCEPTION 'unfinished attachment work' USING ERRCODE='23514';
 END IF;
 IF NEW.state='running' AND (NEW.message_id IS NULL OR NEW.read_count=0 OR NEW.lease_generation=0 OR NEW.lease_until IS NULL OR NEW.lease_until<=clock_timestamp()) THEN
  RAISE EXCEPTION 'attachment work cannot run without a lease' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION app.protect_attachment_work() FROM PUBLIC,lawyerbano_runtime;
CREATE TRIGGER attachment_work_provenance BEFORE INSERT OR UPDATE ON app.attachment_work FOR EACH ROW EXECUTE FUNCTION app.protect_attachment_work();
CREATE TABLE app.attachment_receipts (
 id uuid PRIMARY KEY,
 upload_id uuid NOT NULL UNIQUE,
 owner_id uuid NOT NULL REFERENCES app.accounts(id),
 batch_id uuid NOT NULL REFERENCES app.batches(id),
 material_id uuid,
 assignment_id uuid,
 purpose text NOT NULL CHECK(purpose IN ('material','submission')),
 object_key text NOT NULL UNIQUE CHECK(length(object_key)<=300 AND object_key LIKE 'frozen/'||upload_id::text||'/%'),
 object_version text NOT NULL DEFAULT '',
 object_etag text NOT NULL CHECK(length(object_etag) BETWEEN 1 AND 256),
 sha256 bytea NOT NULL CHECK(octet_length(sha256)=32),
 byte_length bigint NOT NULL CHECK(byte_length>0),
 received_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 FOREIGN KEY(upload_id,material_id,batch_id,owner_id,purpose) REFERENCES app.attachment_uploads(id,material_id,batch_id,owner_id,purpose),
 FOREIGN KEY(upload_id,assignment_id,batch_id,owner_id,purpose) REFERENCES app.attachment_uploads(id,assignment_id,batch_id,owner_id,purpose),
 FOREIGN KEY(upload_id,byte_length) REFERENCES app.attachment_uploads(id,expected_bytes),
 CHECK((purpose='material' AND material_id IS NOT NULL AND assignment_id IS NULL)
    OR (purpose='submission' AND assignment_id IS NOT NULL AND material_id IS NULL)),
 UNIQUE(id,material_id,batch_id),
 UNIQUE(id,assignment_id,batch_id,owner_id),
 UNIQUE(id,sha256,byte_length)
);
CREATE INDEX attachment_receipt_material ON app.attachment_receipts(material_id,batch_id);
CREATE INDEX attachment_receipt_assignment ON app.attachment_receipts(assignment_id,batch_id,owner_id);
CREATE INDEX attachment_receipt_owner ON app.attachment_receipts(owner_id);
CREATE INDEX attachment_receipt_batch ON app.attachment_receipts(batch_id);
CREATE TABLE app.attachment_scan_attempts (
 id uuid PRIMARY KEY,
 receipt_id uuid NOT NULL REFERENCES app.attachment_receipts(id),
 sha256 bytea NOT NULL CHECK(octet_length(sha256)=32),
 byte_length bigint NOT NULL CHECK(byte_length>0),
 state text NOT NULL CHECK(state IN ('released','blocked','inspection_required','scan_error')),
 evidence jsonb NOT NULL CHECK(jsonb_typeof(evidence)='object'),
 finished_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 FOREIGN KEY(receipt_id,sha256,byte_length) REFERENCES app.attachment_receipts(id,sha256,byte_length),
 UNIQUE(id,receipt_id,state)
);
CREATE INDEX attachment_scan_receipt ON app.attachment_scan_attempts(receipt_id,finished_at,id);
CREATE TABLE app.attachment_scan_heads (
 receipt_id uuid PRIMARY KEY REFERENCES app.attachment_receipts(id),
 scan_id uuid NOT NULL UNIQUE,
 state text NOT NULL CHECK(state IN ('released','blocked','inspection_required','scan_error')),
 FOREIGN KEY(scan_id,receipt_id,state) REFERENCES app.attachment_scan_attempts(id,receipt_id,state)
);
CREATE TABLE app.coursework_material_files (
 material_id uuid NOT NULL,
 batch_id uuid NOT NULL,
 revision bigint NOT NULL,
 receipt_id uuid NOT NULL,
 PRIMARY KEY(material_id,revision,receipt_id),
 FOREIGN KEY(material_id,batch_id,revision) REFERENCES app.coursework_material_revisions(material_id,batch_id,revision),
 FOREIGN KEY(receipt_id,material_id,batch_id) REFERENCES app.attachment_receipts(id,material_id,batch_id)
);
CREATE INDEX coursework_material_file_receipt ON app.coursework_material_files(receipt_id,material_id,batch_id);
CREATE TABLE app.attachment_download_grants (
 token_hash bytea PRIMARY KEY CHECK(octet_length(token_hash)=32),
 account_id uuid NOT NULL REFERENCES app.accounts(id),
 session_id uuid NOT NULL REFERENCES app.identity_sessions(id),
 receipt_id uuid NOT NULL REFERENCES app.attachment_receipts(id),
 material_id uuid,
 batch_id uuid NOT NULL REFERENCES app.batches(id),
 material_revision bigint,
 authorization_revision bigint NOT NULL CHECK(authorization_revision>0),
 issued_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 expires_at timestamptz NOT NULL,
 consumed_at timestamptz,
 FOREIGN KEY(receipt_id,material_id,batch_id) REFERENCES app.attachment_receipts(id,material_id,batch_id),
 FOREIGN KEY(material_id,batch_id,material_revision) REFERENCES app.coursework_material_revisions(material_id,batch_id,revision),
 CHECK(expires_at>issued_at AND expires_at<=issued_at+interval '60 seconds'),
 CHECK((material_id IS NULL)=(material_revision IS NULL))
);
CREATE INDEX attachment_grant_account ON app.attachment_download_grants(account_id,expires_at);
CREATE INDEX attachment_grant_session ON app.attachment_download_grants(session_id);
CREATE INDEX attachment_grant_receipt ON app.attachment_download_grants(receipt_id,material_id,batch_id);
CREATE INDEX attachment_grant_material ON app.attachment_download_grants(material_id,batch_id,material_revision);
CREATE INDEX attachment_grant_batch ON app.attachment_download_grants(batch_id);

DO $$
DECLARE t text;
BEGIN
 FOREACH t IN ARRAY ARRAY['coursework_materials','coursework_material_revisions','coursework_assignments','coursework_assignment_revisions','coursework_operations','attachment_uploads','attachment_parts','attachment_work','attachment_receipts','attachment_scan_attempts','attachment_scan_heads','coursework_material_files','attachment_download_grants'] LOOP
  EXECUTE format('ALTER TABLE app.%I ENABLE ROW LEVEL SECURITY',t);
  EXECUTE format('ALTER TABLE app.%I FORCE ROW LEVEL SECURITY',t);
  EXECUTE format('CREATE POLICY %I ON app.%I TO lawyerbano_runtime USING(true) WITH CHECK(true)',t||'_backend',t);
  EXECUTE format('CREATE POLICY %I ON app.%I TO lawyerbano_owner USING(true) WITH CHECK(true)',t||'_owner',t);
  EXECUTE format('GRANT SELECT,INSERT ON app.%I TO lawyerbano_runtime',t);
 END LOOP;
 FOREACH t IN ARRAY ARRAY['coursework_material_revisions','coursework_assignment_revisions','coursework_operations','attachment_receipts','attachment_scan_attempts','coursework_material_files'] LOOP
  EXECUTE format('CREATE TRIGGER %I BEFORE UPDATE OR DELETE ON app.%I FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version()',t||'_immutable',t);
 END LOOP;
END $$;
GRANT UPDATE(revision) ON app.coursework_materials,app.coursework_assignments TO lawyerbano_runtime;
GRANT UPDATE(state,revision,multipart_id) ON app.attachment_uploads TO lawyerbano_runtime;
GRANT UPDATE(etag) ON app.attachment_parts TO lawyerbano_runtime;
GRANT UPDATE(state,phase,source_etag,source_version,prepared_hash,reason) ON app.attachment_work TO lawyerbano_runtime;
GRANT UPDATE ON app.attachment_scan_heads TO lawyerbano_runtime;
GRANT UPDATE(consumed_at) ON app.attachment_download_grants TO lawyerbano_runtime;
