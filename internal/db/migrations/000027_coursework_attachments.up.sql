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
 removed boolean NOT NULL DEFAULT false CHECK(NOT (removed AND published)),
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
 kind text NOT NULL CHECK(kind IN ('material_create','material_edit','material_publish','material_remove','upload_create','upload_parts','upload_complete','upload_cancel','download_issue')),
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
CREATE FUNCTION app.protect_attachment_transfer() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF TG_TABLE_NAME='attachment_uploads' THEN
  IF ROW(NEW.id,NEW.owner_id,NEW.session_id,NEW.batch_id,NEW.material_id,NEW.assignment_id,NEW.purpose,NEW.filename,NEW.expected_bytes,NEW.expires_at,NEW.created_at)
   IS DISTINCT FROM ROW(OLD.id,OLD.owner_id,OLD.session_id,OLD.batch_id,OLD.material_id,OLD.assignment_id,OLD.purpose,OLD.filename,OLD.expected_bytes,OLD.expires_at,OLD.created_at)
   OR (OLD.multipart_id IS NOT NULL AND NEW.multipart_id IS DISTINCT FROM OLD.multipart_id) THEN
   RAISE EXCEPTION 'attachment transfer provenance is immutable' USING ERRCODE='23514';
  END IF;
  IF NEW.revision<>OLD.revision AND NEW.revision<>OLD.revision+1 THEN
   RAISE EXCEPTION 'invalid attachment revision transition' USING ERRCODE='23514';
  END IF;
 ELSE
  IF ROW(NEW.upload_id,NEW.part_number,NEW.byte_length) IS DISTINCT FROM ROW(OLD.upload_id,OLD.part_number,OLD.byte_length)
   OR (OLD.etag IS NOT NULL AND NEW.etag IS DISTINCT FROM OLD.etag) THEN
   RAISE EXCEPTION 'attachment part provenance is immutable' USING ERRCODE='23514';
  END IF;
 END IF;
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION app.protect_attachment_transfer() FROM PUBLIC,lawyerbano_runtime;
CREATE TRIGGER attachment_upload_provenance BEFORE UPDATE ON app.attachment_uploads FOR EACH ROW EXECUTE FUNCTION app.protect_attachment_transfer();
CREATE TRIGGER attachment_part_provenance BEFORE UPDATE ON app.attachment_parts FOR EACH ROW EXECUTE FUNCTION app.protect_attachment_transfer();
CREATE TABLE app.attachment_work (
 id uuid PRIMARY KEY,
 upload_id uuid NOT NULL REFERENCES app.attachment_uploads(id),
 kind text NOT NULL CHECK(kind IN ('attachment_finalize','attachment_scan','attachment_cleanup')),
 phase text NOT NULL CHECK(phase IN ('initiate','complete','freeze','scan','cleanup')),
 operation_generation bigint NOT NULL DEFAULT 1 CHECK(operation_generation>0),
 expected_revision bigint NOT NULL CHECK(expected_revision>0),
 budget_ms integer NOT NULL CHECK(budget_ms BETWEEN 1 AND 20000),
 first_started_at timestamptz,
 deadline_at timestamptz,
 state text NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','running','uncertain','complete','held')),
 source_etag text,
 source_version text NOT NULL DEFAULT '',
 prepared_hash bytea CHECK(octet_length(prepared_hash)=32),
 message_id bigint UNIQUE,
 read_count integer NOT NULL DEFAULT 0 CHECK(read_count BETWEEN 0 AND 5),
 lease_generation bigint NOT NULL DEFAULT 0 CHECK(lease_generation>=0),
 lease_until timestamptz,
 completed_at timestamptz,
 terminal_delivery integer CHECK(terminal_delivery>0),
 reason text NOT NULL DEFAULT '' CHECK(length(reason)<=100),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 UNIQUE(upload_id,kind,operation_generation),
 UNIQUE(id,upload_id),
 CHECK(message_id IS NULL OR message_id>0),
 CHECK(terminal_delivery IS NULL OR (kind='attachment_scan' AND state='held' AND reason='scan_retry_exhausted' AND completed_at IS NOT NULL)),
 CHECK((first_started_at IS NULL)=(deadline_at IS NULL)),
 CHECK(deadline_at=first_started_at+5*budget_ms*interval '1 millisecond'),
 CHECK((kind='attachment_finalize' AND phase IN ('initiate','complete','freeze')) OR (kind='attachment_scan' AND phase='scan') OR (kind='attachment_cleanup' AND phase='cleanup')),
 CHECK(source_etag IS NULL OR (phase='freeze' AND length(source_etag) BETWEEN 1 AND 256)),
 CHECK(source_etag IS NOT NULL OR source_version=''),
 CHECK(prepared_hash IS NULL OR (phase='freeze' AND source_etag IS NOT NULL))
);
CREATE INDEX attachment_work_upload ON app.attachment_work(upload_id,id);
CREATE INDEX attachment_work_pending ON app.attachment_work(state,created_at) WHERE completed_at IS NULL;

CREATE FUNCTION app.protect_attachment_work() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog,app AS $$
DECLARE terminal boolean;
BEGIN
 IF TG_OP='INSERT' THEN
  IF NEW.state<>'pending' OR NEW.phase='freeze' OR NEW.source_etag IS NOT NULL OR NEW.source_version<>'' OR NEW.prepared_hash IS NOT NULL OR NEW.message_id IS NOT NULL OR NEW.read_count<>0 OR NEW.lease_generation<>0 OR NEW.lease_until IS NOT NULL OR NEW.completed_at IS NOT NULL OR NEW.first_started_at IS NOT NULL OR NEW.deadline_at IS NOT NULL OR NEW.terminal_delivery IS NOT NULL THEN
   RAISE EXCEPTION 'attachment work must start unprepared' USING ERRCODE='23514';
  END IF;
  RETURN NEW;
 END IF;
 IF NEW.terminal_delivery IS NOT NULL THEN
 terminal:=NEW.kind='attachment_scan' AND NEW.state='held' AND NEW.reason='scan_retry_exhausted'
  AND NEW.completed_at IS NOT NULL AND NEW.terminal_delivery>=coalesce(OLD.terminal_delivery,OLD.read_count)
  AND (OLD.deadline_at<=clock_timestamp() OR NEW.terminal_delivery>5) AND OLD.state IN ('pending','running','held')
  AND ROW(NEW.phase,NEW.source_etag,NEW.source_version,NEW.prepared_hash,NEW.lease_until,NEW.lease_generation,NEW.read_count)
   IS NOT DISTINCT FROM ROW(OLD.phase,OLD.source_etag,OLD.source_version,OLD.prepared_hash,OLD.lease_until,OLD.lease_generation,OLD.read_count)
  AND EXISTS(SELECT 1 FROM pgmq.q_lawyerbano_jobs q WHERE q.msg_id=OLD.message_id AND q.read_ct=NEW.terminal_delivery
   AND q.vt>clock_timestamp() AND q.message=jsonb_build_object('kind',OLD.kind,'operation_key',OLD.id::text))
  AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held);
 END IF;
 IF NEW.terminal_delivery IS DISTINCT FROM OLD.terminal_delivery AND terminal IS NOT TRUE THEN
  RAISE EXCEPTION 'invalid attachment terminal delivery' USING ERRCODE='23514';
 END IF;
 IF ROW(NEW.id,NEW.upload_id,NEW.kind,NEW.operation_generation,NEW.expected_revision,NEW.created_at,NEW.budget_ms) IS DISTINCT FROM ROW(OLD.id,OLD.upload_id,OLD.kind,OLD.operation_generation,OLD.expected_revision,OLD.created_at,OLD.budget_ms)
 OR (OLD.message_id IS NOT NULL AND NEW.message_id IS DISTINCT FROM OLD.message_id)
 OR (OLD.source_etag IS NOT NULL AND ROW(NEW.source_etag,NEW.source_version) IS DISTINCT FROM ROW(OLD.source_etag,OLD.source_version))
 OR (OLD.prepared_hash IS NOT NULL AND NEW.prepared_hash IS DISTINCT FROM OLD.prepared_hash)
 OR (OLD.first_started_at IS NOT NULL AND ROW(NEW.first_started_at,NEW.deadline_at) IS DISTINCT FROM ROW(OLD.first_started_at,OLD.deadline_at))
 OR (OLD.completed_at IS NOT NULL AND NEW.completed_at IS DISTINCT FROM OLD.completed_at) THEN
  RAISE EXCEPTION 'attachment work provenance is immutable' USING ERRCODE='23514';
 END IF;
 IF NEW.phase<>OLD.phase AND NOT (OLD.phase='complete' AND NEW.phase='freeze' AND OLD.state IN ('running','uncertain') AND NEW.state='running' AND NEW.source_etag IS NOT NULL) THEN
  RAISE EXCEPTION 'invalid attachment phase transition' USING ERRCODE='23514';
 END IF;
 IF NEW.state<>OLD.state AND NOT ((OLD.state='pending' AND NEW.state IN ('running','held')) OR (OLD.state='running' AND NEW.state IN ('uncertain','complete','held')) OR (OLD.state='uncertain' AND NEW.state IN ('running','complete','held'))) THEN
  RAISE EXCEPTION 'invalid attachment work transition' USING ERRCODE='23514';
 END IF;
 IF ROW(NEW.phase,NEW.source_etag,NEW.source_version,NEW.prepared_hash,NEW.reason) IS DISTINCT FROM ROW(OLD.phase,OLD.source_etag,OLD.source_version,OLD.prepared_hash,OLD.reason)
 OR (NEW.state<>OLD.state AND OLD.state IN ('running','uncertain')) THEN
  IF terminal IS NOT TRUE AND (OLD.state NOT IN ('running','uncertain') OR OLD.lease_until IS NULL OR OLD.lease_until<=clock_timestamp()) THEN
   RAISE EXCEPTION 'attachment work lease is not current' USING ERRCODE='23514';
  END IF;
 END IF;
 IF NEW.read_count<OLD.read_count OR NEW.lease_generation<OLD.lease_generation OR NEW.lease_generation>OLD.lease_generation+1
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
 UNIQUE(id,sha256,byte_length),
 UNIQUE(id,upload_id)
);
CREATE INDEX attachment_receipt_material ON app.attachment_receipts(material_id,batch_id);
CREATE INDEX attachment_receipt_assignment ON app.attachment_receipts(assignment_id,batch_id,owner_id);
CREATE INDEX attachment_receipt_owner ON app.attachment_receipts(owner_id);
CREATE INDEX attachment_receipt_batch ON app.attachment_receipts(batch_id);
CREATE TABLE app.attachment_scan_attempts (
 id uuid PRIMARY KEY,
 work_id uuid NOT NULL,
 upload_id uuid NOT NULL,
 lease_generation bigint NOT NULL CHECK(lease_generation BETWEEN 1 AND 5),
 receipt_id uuid NOT NULL REFERENCES app.attachment_receipts(id),
 sha256 bytea NOT NULL CHECK(octet_length(sha256)=32),
 byte_length bigint NOT NULL CHECK(byte_length>0),
 state text NOT NULL CHECK(state IN ('released','blocked','inspection_required','scan_error')),
 evidence jsonb NOT NULL CHECK(jsonb_typeof(evidence)='object'),
 finished_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 released_at timestamptz,
 retry_at timestamptz,
 CHECK(retry_at IS NULL OR (state='scan_error' AND retry_at>finished_at)),
 CHECK((state='released')=(released_at IS NOT NULL)),
 CHECK(released_at IS NULL OR released_at>=finished_at),
 FOREIGN KEY(receipt_id,sha256,byte_length) REFERENCES app.attachment_receipts(id,sha256,byte_length),
 FOREIGN KEY(work_id,upload_id) REFERENCES app.attachment_work(id,upload_id),
 FOREIGN KEY(receipt_id,upload_id) REFERENCES app.attachment_receipts(id,upload_id),
 UNIQUE(work_id,lease_generation),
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
 operation_id uuid NOT NULL,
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
 UNIQUE(account_id,operation_id),
 FOREIGN KEY(receipt_id,material_id,batch_id) REFERENCES app.attachment_receipts(id,material_id,batch_id),
 FOREIGN KEY(material_id,batch_id,material_revision) REFERENCES app.coursework_material_revisions(material_id,batch_id,revision),
 CHECK(expires_at>issued_at AND expires_at<=issued_at+interval '60 seconds'),
 CHECK(consumed_at IS NULL OR (consumed_at>=issued_at AND consumed_at<expires_at)),
 CHECK((material_id IS NULL)=(material_revision IS NULL))
);
CREATE INDEX attachment_grant_account ON app.attachment_download_grants(account_id,expires_at);
CREATE INDEX attachment_grant_session ON app.attachment_download_grants(session_id);
CREATE INDEX attachment_grant_receipt ON app.attachment_download_grants(receipt_id,material_id,batch_id);
CREATE INDEX attachment_grant_material ON app.attachment_download_grants(material_id,batch_id,material_revision);
CREATE INDEX attachment_grant_batch ON app.attachment_download_grants(batch_id);
CREATE FUNCTION app.protect_attachment_grant() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF (to_jsonb(NEW)-'consumed_at') IS DISTINCT FROM (to_jsonb(OLD)-'consumed_at')
  OR OLD.consumed_at IS NOT NULL OR NEW.consumed_at IS NULL THEN
  RAISE EXCEPTION 'attachment grant identity and consumption are immutable' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION app.protect_attachment_grant() FROM PUBLIC,lawyerbano_runtime;
CREATE TRIGGER attachment_grant_provenance BEFORE UPDATE ON app.attachment_download_grants FOR EACH ROW EXECUTE FUNCTION app.protect_attachment_grant();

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

CREATE FUNCTION app.enqueue_attachment_work(target uuid) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE w app.attachment_work; queued bigint;
BEGIN
 SELECT * INTO w FROM app.attachment_work WHERE id=target FOR UPDATE;
 IF NOT FOUND OR EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held) THEN RAISE EXCEPTION 'attachment work unavailable'; END IF;
 IF w.message_id IS NOT NULL THEN RETURN w.message_id; END IF;
 IF w.state<>'pending' THEN RAISE EXCEPTION 'attachment work already started'; END IF;
 SELECT pgmq.send('lawyerbano_jobs',jsonb_build_object('kind',w.kind,'operation_key',w.id::text)) INTO queued;
 UPDATE app.attachment_work SET message_id=queued WHERE id=target;
 RETURN queued;
END $$;

CREATE FUNCTION app.claim_attachment_delivery(message bigint,delivery integer,task_kind text,target uuid)
RETURNS TABLE(lease_generation bigint,lease_until timestamptz)
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE q record; w app.attachment_work; started timestamptz; deadline timestamptz; until_at timestamptz;
BEGIN
 SELECT read_ct,vt,qj.message INTO q FROM pgmq.q_lawyerbano_jobs qj WHERE msg_id=$1 FOR UPDATE;
 IF NOT FOUND OR delivery IS NULL OR delivery NOT BETWEEN 1 AND 5 OR q.read_ct<>delivery OR q.vt<=clock_timestamp()
 OR task_kind IS NULL OR target IS NULL OR q.message<>jsonb_build_object('kind',task_kind,'operation_key',target::text)
 OR EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held) THEN RETURN; END IF;
 SELECT * INTO w FROM app.attachment_work WHERE id=target FOR UPDATE;
 IF NOT FOUND OR w.message_id IS DISTINCT FROM message OR w.kind<>task_kind OR w.state='held' THEN RETURN; END IF;
 IF w.phase='scan' AND w.state<>'complete' AND EXISTS(
  SELECT 1 FROM app.attachment_scan_attempts a WHERE a.work_id=w.id
   AND ((a.lease_generation=w.lease_generation AND w.read_count=delivery) OR a.retry_at>clock_timestamp())) THEN RETURN; END IF;
 IF w.read_count=delivery THEN
  IF w.lease_until>clock_timestamp() AND w.deadline_at>clock_timestamp() THEN RETURN QUERY SELECT w.lease_generation,w.lease_until; END IF;
  RETURN;
 END IF;
 IF delivery<=w.read_count THEN RETURN; END IF;
 started:=coalesce(w.first_started_at,clock_timestamp());
 deadline:=coalesce(w.deadline_at,started+5*w.budget_ms*interval '1 millisecond');
 IF deadline<=clock_timestamp() THEN RETURN; END IF;
 until_at:=least(q.vt,clock_timestamp()+w.budget_ms*interval '1 millisecond',deadline);
 UPDATE app.attachment_work SET first_started_at=started,deadline_at=deadline,read_count=delivery,
  lease_generation=w.lease_generation+1,lease_until=until_at,state=CASE WHEN w.state='pending' THEN 'running' ELSE w.state END WHERE id=target;
 RETURN QUERY SELECT w.lease_generation+1,until_at;
END $$;

CREATE FUNCTION app.check_attachment_delivery(message bigint,delivery integer,target uuid,generation bigint) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE q record; w app.attachment_work;
BEGIN
 SELECT read_ct,vt,qj.message INTO q FROM pgmq.q_lawyerbano_jobs qj WHERE msg_id=$1 FOR UPDATE;
 IF NOT FOUND OR delivery IS NULL OR delivery NOT BETWEEN 1 AND 5 OR q.read_ct<>delivery OR q.vt<=clock_timestamp()
 OR target IS NULL OR generation IS NULL OR generation<=0
 OR EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held) THEN RETURN false; END IF;
 SELECT * INTO w FROM app.attachment_work WHERE id=target FOR UPDATE;
 RETURN FOUND AND w.message_id=message AND w.read_count=delivery AND w.lease_generation=generation
  AND w.lease_until>clock_timestamp() AND w.deadline_at>clock_timestamp() AND w.state<>'held'
  AND q.message=jsonb_build_object('kind',w.kind,'operation_key',w.id::text);
END $$;

CREATE FUNCTION app.renew_attachment_delivery(message bigint,delivery integer,target uuid,generation bigint) RETURNS timestamptz
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE until_at timestamptz;
BEGIN
 IF app.check_attachment_delivery(message,delivery,target,generation) IS NOT TRUE THEN RETURN NULL; END IF;
 SELECT lease_until INTO until_at FROM app.attachment_work WHERE id=target;
 RETURN until_at;
END $$;

CREATE FUNCTION app.attachment_effect_complete(target uuid) RETURNS boolean
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 SELECT EXISTS(SELECT 1 FROM app.attachment_work w JOIN app.attachment_uploads u ON u.id=w.upload_id
 WHERE w.id=target AND (w.state='complete' OR (w.state='held' AND w.reason='scan_retry_exhausted' AND w.terminal_delivery IS NOT NULL AND w.completed_at IS NOT NULL)) AND CASE w.phase
  WHEN 'initiate' THEN u.multipart_id IS NOT NULL AND u.revision>=w.expected_revision+1
  WHEN 'freeze' THEN EXISTS(SELECT 1 FROM app.attachment_receipts r WHERE r.upload_id=u.id
   AND r.object_key='frozen/'||u.id::text||'/'||w.id::text AND r.sha256=w.prepared_hash AND r.byte_length=u.expected_bytes)
  WHEN 'scan' THEN (w.state='held' AND u.state='scan_error' AND EXISTS(SELECT 1 FROM app.attachment_receipts r WHERE r.upload_id=u.id))
   OR EXISTS(SELECT 1 FROM app.attachment_receipts r JOIN app.attachment_scan_heads h ON h.receipt_id=r.id
   JOIN app.attachment_scan_attempts a ON a.id=h.scan_id AND a.receipt_id=r.id AND a.state=h.state
   WHERE r.upload_id=u.id AND a.work_id=w.id AND a.retry_at IS NULL AND a.sha256=r.sha256 AND a.byte_length=r.byte_length)
  WHEN 'cleanup' THEN u.state IN ('canceled','expired')
  ELSE false END);
$$;

CREATE FUNCTION app.finish_attachment_delivery(message bigint,delivery integer,target uuid,generation bigint) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
 IF app.check_attachment_delivery(message,delivery,target,generation) IS NOT TRUE OR NOT app.attachment_effect_complete(target) THEN RETURN false; END IF;
 UPDATE app.attachment_work SET completed_at=coalesce(completed_at,clock_timestamp()) WHERE id=target;
 RETURN FOUND;
END $$;

CREATE FUNCTION app.attachment_delivery_completed(message bigint,delivery integer,task_kind text,target text) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE operation uuid; generation bigint; terminal integer; q record;
BEGIN
 IF target IS NULL OR target !~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN RETURN false; END IF;
 operation:=target::uuid;
 SELECT read_ct,vt,qj.message INTO q FROM pgmq.q_lawyerbano_jobs qj WHERE msg_id=$1 FOR UPDATE;
 IF NOT FOUND OR delivery IS NULL OR q.read_ct<>delivery OR q.vt<=clock_timestamp()
  OR q.message IS DISTINCT FROM jsonb_build_object('kind',task_kind,'operation_key',target)
  OR EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held) THEN RETURN false; END IF;
 SELECT lease_generation,terminal_delivery INTO generation,terminal FROM app.attachment_work WHERE id=operation AND message_id=message AND kind=task_kind AND completed_at IS NOT NULL FOR UPDATE;
 IF NOT FOUND THEN RETURN false; END IF;
 IF terminal IS NOT NULL THEN
  IF terminal<>delivery OR NOT app.attachment_effect_complete(operation) THEN RETURN false; END IF;
  RETURN EXISTS(SELECT 1 FROM pgmq.q_lawyerbano_jobs qj WHERE qj.msg_id=$1 AND qj.read_ct=delivery
   AND qj.message=jsonb_build_object('kind',task_kind,'operation_key',target) AND qj.vt>clock_timestamp())
   AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held);
 END IF;
 RETURN app.check_attachment_delivery(message,delivery,operation,generation) AND app.attachment_effect_complete(operation);
END $$;

CREATE FUNCTION app.exhaust_attachment_scan(message bigint,delivery integer,task_kind text,target uuid) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE q record; w app.attachment_work; u app.attachment_uploads; attempts bigint;
BEGIN
 SELECT read_ct,vt,qj.message INTO q FROM pgmq.q_lawyerbano_jobs qj WHERE msg_id=$1 FOR UPDATE;
 IF NOT FOUND OR delivery IS NULL OR delivery<1 OR q.read_ct<>delivery OR q.vt<=clock_timestamp()
  OR task_kind IS DISTINCT FROM 'attachment_scan' OR target IS NULL
  OR q.message IS DISTINCT FROM jsonb_build_object('kind',task_kind,'operation_key',target::text)
  OR EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held) THEN RETURN false; END IF;
 SELECT * INTO w FROM app.attachment_work WHERE id=target FOR UPDATE;
 IF NOT FOUND OR w.message_id IS DISTINCT FROM message OR w.kind<>task_kind
  OR (coalesce(w.deadline_at>clock_timestamp(),true) AND delivery<=5)
  OR delivery<coalesce(w.terminal_delivery,w.read_count) OR w.state NOT IN ('pending','running','held') THEN RETURN false; END IF;
 SELECT * INTO u FROM app.attachment_uploads WHERE id=w.upload_id FOR UPDATE;
 IF NOT FOUND OR u.state NOT IN ('quarantined','scan_error')
  OR NOT EXISTS(SELECT 1 FROM app.attachment_receipts r WHERE r.upload_id=u.id) THEN RETURN false; END IF;
 SELECT count(*) INTO attempts FROM app.attachment_scan_attempts WHERE work_id=w.id;
 IF w.terminal_delivery IS NULL THEN
  IF u.revision<>w.expected_revision+attempts THEN RETURN false; END IF;
  IF attempts>0 AND NOT EXISTS(SELECT 1 FROM app.attachment_receipts r
   JOIN app.attachment_scan_heads h ON h.receipt_id=r.id
   JOIN app.attachment_scan_attempts a ON a.id=h.scan_id AND a.receipt_id=r.id AND a.state=h.state
   WHERE r.upload_id=u.id AND a.work_id=w.id AND a.state='scan_error' AND a.retry_at IS NOT NULL
    AND a.sha256=r.sha256 AND a.byte_length=r.byte_length) THEN RETURN false; END IF;
  UPDATE app.attachment_uploads SET state='scan_error',revision=revision+1 WHERE id=u.id;
 END IF;
 UPDATE app.attachment_work SET state='held',reason='scan_retry_exhausted',completed_at=coalesce(completed_at,clock_timestamp()),terminal_delivery=delivery WHERE id=target;
 RETURN true;
END $$;

CREATE FUNCTION app.defer_attachment_scan(message bigint,delivery integer,target uuid,generation bigint) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE retry_at timestamptz;
BEGIN
 IF app.check_attachment_delivery(message,delivery,target,generation) IS NOT TRUE THEN RETURN false; END IF;
 SELECT a.retry_at INTO retry_at FROM app.attachment_scan_attempts a JOIN app.attachment_work w ON w.id=a.work_id
  JOIN app.attachment_scan_heads h ON h.scan_id=a.id AND h.receipt_id=a.receipt_id
  WHERE w.id=target AND w.kind='attachment_scan' AND w.state='running' AND a.lease_generation=generation
   AND a.state='scan_error' AND a.retry_at>clock_timestamp() AND a.retry_at<w.deadline_at AND delivery<5;
 IF NOT FOUND THEN RETURN false; END IF;
 UPDATE pgmq.q_lawyerbano_jobs SET vt=retry_at WHERE msg_id=$1;
 UPDATE app.attachment_work SET lease_until=least(lease_until,retry_at) WHERE id=target;
 RETURN true;
END $$;

REVOKE ALL ON FUNCTION app.enqueue_attachment_work(uuid),app.claim_attachment_delivery(bigint,integer,text,uuid),app.check_attachment_delivery(bigint,integer,uuid,bigint),app.renew_attachment_delivery(bigint,integer,uuid,bigint),app.finish_attachment_delivery(bigint,integer,uuid,bigint),app.attachment_delivery_completed(bigint,integer,text,text),app.attachment_effect_complete(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.enqueue_attachment_work(uuid),app.claim_attachment_delivery(bigint,integer,text,uuid),app.check_attachment_delivery(bigint,integer,uuid,bigint),app.renew_attachment_delivery(bigint,integer,uuid,bigint),app.finish_attachment_delivery(bigint,integer,uuid,bigint),app.attachment_delivery_completed(bigint,integer,text,text) TO lawyerbano_runtime;
REVOKE ALL ON FUNCTION app.defer_attachment_scan(bigint,integer,uuid,bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.defer_attachment_scan(bigint,integer,uuid,bigint) TO lawyerbano_runtime;
REVOKE ALL ON FUNCTION app.exhaust_attachment_scan(bigint,integer,text,uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.exhaust_attachment_scan(bigint,integer,text,uuid) TO lawyerbano_runtime;
