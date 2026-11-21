CREATE TABLE app.media_discovery_requests (
 id uuid PRIMARY KEY,
 task_id uuid NOT NULL UNIQUE,
 operation_id uuid NOT NULL UNIQUE,
 mutation_id uuid NOT NULL UNIQUE,
 primary_receipt_id uuid NOT NULL REFERENCES app.live_webhook_receipts(id),
 apply_operation_id uuid NOT NULL REFERENCES app.live_operations(id),
 class_id uuid NOT NULL REFERENCES app.classes(id),
 class_revision bigint NOT NULL CHECK(class_revision BETWEEN 1 AND 9007199254740991),
 batch_id uuid NOT NULL REFERENCES app.batches(id),
 generation bigint NOT NULL CHECK(generation BETWEEN 1 AND 9007199254740991),
 environment text NOT NULL CHECK(environment ~ '^[A-Za-z0-9._-]{1,64}$'),
 stream_account_id text NOT NULL CHECK(octet_length(stream_account_id) BETWEEN 1 AND 256),
 provider_account_id text NOT NULL CHECK(octet_length(provider_account_id) BETWEEN 1 AND 256),
 owner_id text NOT NULL CHECK(octet_length(owner_id) BETWEEN 1 AND 256),
 meeting_id text NOT NULL CHECK(octet_length(meeting_id) BETWEEN 1 AND 256),
 occurrence_id text NOT NULL CHECK(octet_length(occurrence_id) BETWEEN 1 AND 2048),
 file_ids text[] NOT NULL CHECK(cardinality(file_ids) BETWEEN 1 AND 256 AND array_position(file_ids,NULL) IS NULL),
 file_ids_sha256 text NOT NULL CHECK(file_ids_sha256 ~ '^[0-9a-f]{64}$'),
 layout_policy text NOT NULL CHECK(octet_length(layout_policy) BETWEEN 1 AND 100),
 semantic_body bytea NOT NULL CHECK(octet_length(semantic_body) BETWEEN 1 AND 131072),
 semantic_sha256 text NOT NULL UNIQUE CHECK(semantic_sha256=encode(sha256(semantic_body),'hex')),
 event_body bytea NOT NULL CHECK(octet_length(event_body) BETWEEN 1 AND 131072),
 snapshot_body bytea NOT NULL CHECK(octet_length(snapshot_body) BETWEEN 1 AND 131072),
 snapshot_sha256 bytea NOT NULL CHECK(snapshot_sha256=sha256(snapshot_body)),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 131072),
 body_sha256 bytea NOT NULL CHECK(body_sha256=sha256(body)),
 checked_at timestamptz NOT NULL,
 window_from timestamptz NOT NULL,
 window_until timestamptz NOT NULL,
 UNIQUE(class_id,generation),
 FOREIGN KEY(class_id,class_revision) REFERENCES app.class_revisions(class_id,revision),
 CHECK(window_from=date_trunc('day',window_from AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'),
 CHECK(window_until=window_from+interval '24 hours')
);
CREATE INDEX media_discovery_receipt ON app.media_discovery_requests(primary_receipt_id);
CREATE INDEX media_discovery_apply ON app.media_discovery_requests(apply_operation_id);
CREATE INDEX media_discovery_batch ON app.media_discovery_requests(batch_id);
CREATE TABLE app.media_discovery_receipts (
 receipt_id uuid PRIMARY KEY REFERENCES app.live_webhook_receipts(id),
 apply_operation_id uuid NOT NULL UNIQUE REFERENCES app.live_operations(id),
 request_id uuid NOT NULL REFERENCES app.media_discovery_requests(id),
 event_body bytea NOT NULL CHECK(octet_length(event_body) BETWEEN 1 AND 131072),
 event_sha256 bytea NOT NULL CHECK(event_sha256=sha256(event_body))
);
CREATE INDEX media_discovery_alias_request ON app.media_discovery_receipts(request_id);

CREATE FUNCTION app.validate_discovery_receipt() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
DECLARE e jsonb; w jsonb; snapshot jsonb; original bytea; op app.live_operations%ROWTYPE; r app.media_discovery_requests%ROWTYPE;
BEGIN
 e:=convert_from(NEW.event_body,'UTF8')::jsonb;
 SELECT * INTO op FROM app.live_operations WHERE id=NEW.apply_operation_id;
 IF NOT FOUND OR op.kind<>'webhook_apply' OR op.resource_kind<>'webhook' OR op.state<>'confirmed'
  OR convert_from(op.result_body,'UTF8')::jsonb->'data' IS DISTINCT FROM e
  OR convert_from(op.intent_body,'UTF8')::jsonb->'request' IS DISTINCT FROM e
  OR e->'Event'->>'Event'<>'recording.completed' OR e->'Event'->>'Supported'<>'true'
  OR op.resource_id::text IS DISTINCT FROM e->'Event'->>'ReceiptID'
 THEN RAISE EXCEPTION 'discovery requires confirmed original application'; END IF;
 IF TG_TABLE_NAME='media_discovery_requests' THEN
  r:=NEW;
  IF r.primary_receipt_id::text IS DISTINCT FROM e->'Event'->>'ReceiptID' THEN RAISE EXCEPTION 'foreign discovery receipt'; END IF;
 ELSE
  SELECT * INTO r FROM app.media_discovery_requests WHERE id=NEW.request_id;
  IF NOT FOUND OR NEW.receipt_id::text IS DISTINCT FROM e->'Event'->>'ReceiptID' THEN RAISE EXCEPTION 'foreign discovery alias'; END IF;
 END IF;
 IF r.class_id::text IS DISTINCT FROM e->>'ClassID' OR r.class_revision::text IS DISTINCT FROM e->>'ClassRevision'
  OR r.provider_account_id IS DISTINCT FROM e->'Event'->>'AccountID' OR r.owner_id IS DISTINCT FROM e->'Event'->>'OwnerID'
  OR r.meeting_id IS DISTINCT FROM e->'Event'->>'MeetingID' OR r.occurrence_id IS DISTINCT FROM e->'Event'->>'OccurrenceID'
  OR r.file_ids COLLATE "C" IS DISTINCT FROM ARRAY(SELECT DISTINCT value COLLATE "C" FROM jsonb_array_elements_text(e->'Event'->'RecordingFileIDs') AS files(value) ORDER BY 1)
 THEN RAISE EXCEPTION 'discovery scope mismatch'; END IF;
 SELECT body INTO original FROM app.class_revisions WHERE class_id=r.class_id AND revision=r.class_revision;
 IF NOT FOUND OR original IS DISTINCT FROM r.snapshot_body THEN RAISE EXCEPTION 'discovery original snapshot mismatch'; END IF;
 snapshot:=convert_from(original,'UTF8')::jsonb;
 w:=convert_from(r.body,'UTF8')::jsonb;
 IF snapshot->>'BatchID' IS DISTINCT FROM r.batch_id::text
  OR w->>'TaskID' IS DISTINCT FROM r.task_id::text OR w->>'OperationID' IS DISTINCT FROM r.operation_id::text
  OR w->>'MutationOperationID' IS DISTINCT FROM r.mutation_id::text
  OR w->>'ClassID' IS DISTINCT FROM r.class_id::text OR w->>'ClassRevision' IS DISTINCT FROM r.class_revision::text
  OR w->>'BatchID' IS DISTINCT FROM r.batch_id::text OR w->>'Revision' IS DISTINCT FROM r.generation::text
  OR w->>'Stage' IS DISTINCT FROM 'discovery' OR w->'Authority' IS DISTINCT FROM snapshot->'Work'->'Authority'
  OR (w->>'CheckedAt')::timestamptz IS DISTINCT FROM r.checked_at
  OR w->'Discovery'->>'Environment' IS DISTINCT FROM r.environment
  OR w->'Discovery'->>'AccountID' IS DISTINCT FROM r.provider_account_id
  OR w->'Discovery'->>'OwnerID' IS DISTINCT FROM r.owner_id
  OR w->'Discovery'->>'MeetingID' IS DISTINCT FROM r.meeting_id
  OR w->'Discovery'->>'OccurrenceID' IS DISTINCT FROM r.occurrence_id
  OR w->'Discovery'->>'LayoutPolicy' IS DISTINCT FROM r.layout_policy
  OR (w->'Discovery'->'Window'->>'From')::timestamptz IS DISTINCT FROM r.window_from
  OR (w->'Discovery'->'Window'->>'Until')::timestamptz IS DISTINCT FROM r.window_until
  OR r.checked_at IS DISTINCT FROM (convert_from(r.event_body,'UTF8')::jsonb->'Event'->>'EventAt')::timestamptz
  OR r.window_from IS DISTINCT FROM date_trunc('day',(convert_from(r.event_body,'UTF8')::jsonb->'Event'->>'StartedAt')::timestamptz AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'
 THEN RAISE EXCEPTION 'discovery work association mismatch'; END IF;
 IF convert_from(r.semantic_body,'UTF8')::jsonb IS DISTINCT FROM jsonb_build_object(
  'Version',1,'Environment',r.environment,'Account',r.provider_account_id,'Owner',r.owner_id,'Meeting',r.meeting_id,
  'Occurrence',r.occurrence_id,'Class',r.class_id::text,'Batch',r.batch_id::text,'ClassRevision',r.class_revision,'Files',r.file_ids,'Layout',r.layout_policy)
 THEN RAISE EXCEPTION 'discovery semantic association mismatch'; END IF;
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION app.validate_discovery_receipt() FROM PUBLIC;
DO $$
DECLARE tab text;
BEGIN
 FOREACH tab IN ARRAY ARRAY['media_discovery_requests','media_discovery_receipts'] LOOP
  EXECUTE format('ALTER TABLE app.%I ENABLE ROW LEVEL SECURITY',tab);
  EXECUTE format('ALTER TABLE app.%I FORCE ROW LEVEL SECURITY',tab);
  EXECUTE format('REVOKE ALL ON app.%I FROM PUBLIC',tab);
  EXECUTE format('CREATE POLICY runtime_discovery ON app.%I TO lawyerbano_runtime USING(true) WITH CHECK(true)',tab);
  EXECUTE format('CREATE POLICY owner_discovery ON app.%I TO lawyerbano_owner USING(true) WITH CHECK(true)',tab);
  EXECUTE format('GRANT SELECT,INSERT ON app.%I TO lawyerbano_runtime',tab);
  EXECUTE format('CREATE TRIGGER immutable_discovery BEFORE UPDATE OR DELETE ON app.%I FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version()',tab);
  EXECUTE format('CREATE TRIGGER validate_discovery BEFORE INSERT ON app.%I FOR EACH ROW EXECUTE FUNCTION app.validate_discovery_receipt()',tab);
  EXECUTE format('CREATE TRIGGER discovery_revision AFTER INSERT ON app.%I FOR EACH ROW EXECUTE FUNCTION app.bump_live_revision()',tab);
 END LOOP;
END $$;

ALTER TABLE app.live_job_schedules DROP CONSTRAINT live_job_schedules_kind_check, DROP CONSTRAINT live_job_schedules_check;
ALTER TABLE app.live_job_schedules ADD CONSTRAINT live_job_schedules_kind_check CHECK(kind IN ('live_host','live_schedule','live_registration','live_permit_registration','live_recording','live_media_prepare')),
 ADD CONSTRAINT live_job_schedules_check CHECK(generation>=0 AND (kind IN ('live_recording','live_media_prepare') OR generation=0 OR (kind='live_permit_registration' AND generation=1)));

CREATE FUNCTION app.discovery_delivery_ready(id bigint) RETURNS boolean
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 SELECT NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held) AND EXISTS(
 SELECT 1 FROM app.live_job_schedules s JOIN app.media_discovery_requests r ON r.class_id=s.operation_key AND r.generation=s.generation
 JOIN app.media_work_requests w ON w.task_id=r.task_id AND w.operation_id=r.operation_id AND w.body=r.body AND w.body_sha256=r.body_sha256
 JOIN app.live_operations o ON o.id=w.operation_id AND o.kind='media_plan' AND o.resource_kind='media_task' AND o.resource_id=w.task_id AND o.state='confirmed'
 WHERE s.message_id=$1 AND s.kind='live_media_prepare'
 AND convert_from(o.result_body,'UTF8')::jsonb->'data'=convert_from(o.intent_body,'UTF8')::jsonb->'request'
 AND convert_from(o.result_body,'UTF8')::jsonb->'data'->>'BodySHA256'=encode(r.body_sha256,'hex'));
$$;
REVOKE ALL ON FUNCTION app.discovery_delivery_ready(bigint) FROM PUBLIC;

CREATE OR REPLACE FUNCTION app.enqueue_live_job(task_kind text,target uuid,task_generation bigint) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE queued bigint;
BEGIN
 IF task_kind IS NULL OR target IS NULL OR task_generation IS NULL OR task_kind NOT IN('live_host','live_schedule','live_registration','live_permit_registration','live_recording','live_media_prepare')
  OR task_generation<0 OR (task_kind NOT IN('live_recording','live_media_prepare') AND task_generation<>0 AND NOT(task_kind='live_permit_registration' AND task_generation=1))
 THEN RAISE EXCEPTION 'invalid live job'; END IF;
 PERFORM pg_advisory_xact_lock(hashtextextended('live-job:'||task_kind||':'||target::text||':'||task_generation::text,724024));
 SELECT message_id INTO queued FROM app.live_job_schedules WHERE kind=task_kind AND operation_key=target AND generation=task_generation;
 IF FOUND THEN RETURN queued; END IF;
 IF task_kind='live_media_prepare' THEN
  IF EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held) OR NOT EXISTS(
   SELECT 1 FROM app.media_discovery_requests r JOIN app.media_discovery_receipts a ON a.request_id=r.id AND a.receipt_id=r.primary_receipt_id AND a.apply_operation_id=r.apply_operation_id
   WHERE r.class_id=target AND r.generation=task_generation)
  THEN RAISE EXCEPTION 'discovery request unavailable'; END IF;
 ELSE
 IF EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held) OR NOT EXISTS(
  SELECT 1 FROM app.live_job_candidates(true,true,true) c WHERE c.kind=task_kind AND c.operation_key=target AND c.generation=task_generation)
 THEN RAISE EXCEPTION 'live job unavailable'; END IF;
 END IF;
 SELECT pgmq.send('lawyerbano_jobs',jsonb_build_object('kind',task_kind,'operation_key',target::text)) INTO queued;
 INSERT INTO app.live_job_schedules(kind,operation_key,generation,message_id) VALUES(task_kind,target,task_generation,queued);
 RETURN queued;
END $$;
REVOKE ALL ON FUNCTION app.enqueue_live_job(text,uuid,bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.enqueue_live_job(text,uuid,bigint) TO lawyerbano_runtime;

CREATE FUNCTION app.read_live_job(intake boolean,scheduling boolean,joining boolean,discovery boolean)
RETURNS TABLE(msg_id bigint,read_count integer,message jsonb)
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 WITH available AS (
  SELECT q.msg_id FROM pgmq.q_lawyerbano_jobs q
  WHERE q.vt<=clock_timestamp() AND CASE q.message->>'kind'
   WHEN 'live_media_prepare' THEN $1 IS TRUE AND $4 IS TRUE AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held)
   WHEN 'live_webhook' THEN $1 IS TRUE AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held)
   WHEN 'live_recording' THEN $1 IS TRUE AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held)
   WHEN 'live_host' THEN $1 IS TRUE AND $2 IS TRUE AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held)
   WHEN 'live_schedule' THEN $1 IS TRUE AND $2 IS TRUE AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held)
   WHEN 'live_registration' THEN $1 IS TRUE AND $2 IS TRUE AND $3 IS TRUE AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held)
   WHEN 'live_permit_registration' THEN $1 IS TRUE AND $2 IS TRUE AND $3 IS TRUE AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held)
   ELSE true END
  ORDER BY q.msg_id LIMIT 1 FOR UPDATE SKIP LOCKED
 ), selected AS (
  UPDATE pgmq.q_lawyerbano_jobs q SET last_read_at=clock_timestamp(),
   vt=clock_timestamp()+CASE WHEN q.message->>'kind' IN ('finance_report','document_render','export_csv') THEN interval '90 seconds' ELSE interval '30 seconds' END,
   read_ct=q.read_ct+1 FROM available a WHERE q.msg_id=a.msg_id
  RETURNING q.msg_id,q.read_ct,q.message
 ) SELECT selected.msg_id,selected.read_ct,selected.message FROM selected;
$$;
REVOKE ALL ON FUNCTION app.read_live_job(boolean,boolean,boolean,boolean) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.read_live_job(boolean,boolean,boolean,boolean) TO lawyerbano_runtime;

CREATE OR REPLACE FUNCTION app.read_live_job(intake boolean,scheduling boolean,joining boolean)
RETURNS TABLE(msg_id bigint,read_count integer,message jsonb)
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 SELECT * FROM app.read_live_job($1,$2,$3,false);
$$;
CREATE OR REPLACE FUNCTION app.live_delivery_bound(id bigint,kind text,operation text) RETURNS boolean
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 SELECT ($2='live_media_prepare' AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held)
 AND EXISTS(SELECT 1 FROM app.live_job_schedules s JOIN app.media_discovery_requests r ON r.class_id=s.operation_key AND r.generation=s.generation
 WHERE s.message_id=$1 AND s.kind=$2 AND s.operation_key::text=$3))
 OR ($2='live_webhook' AND EXISTS(SELECT 1 FROM app.live_webhook_queue q WHERE q.message_id=$1 AND q.receipt_id::text=$3))
 OR ($2 IN ('live_host','live_schedule','live_registration','live_permit_registration','live_recording')
 AND EXISTS(SELECT 1 FROM app.live_job_schedules s WHERE s.message_id=$1 AND s.kind=$2 AND s.operation_key::text=$3));
$$;
CREATE OR REPLACE FUNCTION app.claim_live_delivery(id bigint,delivery integer,kind text,operation text) RETURNS timestamptz
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE current_delivery integer; until_at timestamptz; body jsonb;
BEGIN
 SELECT read_ct,vt,message INTO current_delivery,until_at,body FROM pgmq.q_lawyerbano_jobs WHERE msg_id=id FOR UPDATE;
 IF NOT FOUND OR delivery IS NULL OR delivery<1 OR delivery>5 OR current_delivery<>delivery OR until_at<=clock_timestamp()
  OR kind IS NULL OR operation IS NULL OR body<>jsonb_build_object('kind',kind,'operation_key',operation)
  OR NOT app.live_delivery_bound(id,kind,operation) THEN RETURN NULL; END IF;
 INSERT INTO app.live_delivery_attempts(message_id,read_count,lease_until) VALUES(id,delivery,until_at)
 ON CONFLICT(message_id) DO UPDATE SET read_count=EXCLUDED.read_count,lease_until=EXCLUDED.lease_until,completed_at=NULL
 WHERE app.live_delivery_attempts.read_count<EXCLUDED.read_count;
 SELECT lease_until INTO until_at FROM app.live_delivery_attempts WHERE message_id=id AND read_count=delivery AND lease_until>clock_timestamp();
 RETURN until_at;
END $$;
CREATE OR REPLACE FUNCTION app.check_live_delivery(id bigint,delivery integer,kind text,operation text) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE current_delivery integer; until_at timestamptz; body jsonb; attempt_delivery integer; attempt_until timestamptz;
BEGIN
 SELECT read_ct,vt,message INTO current_delivery,until_at,body FROM pgmq.q_lawyerbano_jobs WHERE msg_id=id FOR UPDATE;
 IF NOT FOUND OR current_delivery<>delivery OR kind IS NULL OR operation IS NULL
  OR body<>jsonb_build_object('kind',kind,'operation_key',operation) OR NOT app.live_delivery_bound(id,kind,operation) THEN RETURN false; END IF;
 SELECT read_count,lease_until INTO attempt_delivery,attempt_until FROM app.live_delivery_attempts WHERE message_id=id FOR UPDATE;
 RETURN FOUND AND delivery BETWEEN 1 AND 5 AND attempt_delivery=delivery AND until_at>clock_timestamp() AND attempt_until>clock_timestamp();
END $$;
CREATE OR REPLACE FUNCTION app.complete_live_delivery(id bigint,delivery integer,kind text,operation text) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
 IF (kind='live_media_prepare' AND NOT app.discovery_delivery_ready(id)) OR NOT app.check_live_delivery(id,delivery,kind,operation) THEN RETURN false; END IF;
 UPDATE app.live_delivery_attempts SET completed_at=COALESCE(completed_at,clock_timestamp()) WHERE message_id=id AND read_count=delivery;
 RETURN FOUND;
END $$;
REVOKE ALL ON FUNCTION app.live_delivery_bound(bigint,text,text),app.claim_live_delivery(bigint,integer,text,text),app.check_live_delivery(bigint,integer,text,text),app.complete_live_delivery(bigint,integer,text,text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.claim_live_delivery(bigint,integer,text,text),app.check_live_delivery(bigint,integer,text,text),app.complete_live_delivery(bigint,integer,text,text) TO lawyerbano_runtime;

CREATE OR REPLACE FUNCTION app.archive_job(id bigint,delivery integer) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE current_delivery integer; until_at timestamptz; kind text; operation text;
BEGIN
 SELECT read_ct,vt,message->>'kind',message->>'operation_key' INTO current_delivery,until_at,kind,operation FROM pgmq.q_lawyerbano_jobs WHERE msg_id=id FOR UPDATE;
 IF NOT FOUND OR current_delivery<>delivery OR until_at<=clock_timestamp() THEN RETURN false; END IF;
 IF kind IN ('payment_event','payment_reconcile','finance_report','document_render','export_csv') AND NOT EXISTS(SELECT 1 FROM app.job_attempts WHERE operation_key='payment-delivery:'||id AND revision=delivery AND completed_at IS NOT NULL) THEN RETURN false; END IF;
 IF kind IN ('live_webhook','live_host','live_schedule','live_registration','live_permit_registration','live_recording','live_media_prepare') AND
  (NOT app.check_live_delivery(id,delivery,kind,operation) OR NOT EXISTS(SELECT 1 FROM app.live_delivery_attempts WHERE message_id=id AND read_count=delivery AND completed_at IS NOT NULL)) THEN RETURN false; END IF;
 IF kind='live_media_prepare' AND NOT app.discovery_delivery_ready(id) THEN RETURN false; END IF;
 RETURN pgmq.archive('lawyerbano_jobs',id);
END $$;

CREATE FUNCTION app.fail_discovery_delivery(id bigint,delivery integer,operation text,code text,is_terminal boolean) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
 PERFORM app.lock_recovery_epoch();
 PERFORM 1 FROM pgmq.q_lawyerbano_jobs q WHERE q.msg_id=id AND q.read_ct=delivery AND q.vt>clock_timestamp()
  AND q.message=jsonb_build_object('kind','live_media_prepare','operation_key',operation) FOR UPDATE;
 IF NOT FOUND OR NOT app.live_delivery_bound(id,'live_media_prepare',operation) THEN RETURN false; END IF;
 RETURN app.fail_job(id,delivery,code,is_terminal);
END $$;
REVOKE ALL ON FUNCTION app.fail_discovery_delivery(bigint,integer,text,text,boolean) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.fail_discovery_delivery(bigint,integer,text,text,boolean) TO lawyerbano_runtime;
