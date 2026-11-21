CREATE OR REPLACE FUNCTION app.enqueue_live_job(task_kind text,target uuid,task_generation bigint) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE queued bigint;
BEGIN
 IF task_kind IS NULL OR target IS NULL OR task_generation IS NULL OR task_kind NOT IN('live_host','live_schedule','live_registration','live_permit_registration','live_recording')
  OR task_generation<0 OR (task_kind<>'live_recording' AND task_generation<>0 AND NOT(task_kind='live_permit_registration' AND task_generation=1))
 THEN RAISE EXCEPTION 'invalid live job'; END IF;
 PERFORM pg_advisory_xact_lock(hashtextextended('live-job:'||task_kind||':'||target::text||':'||task_generation::text,724024));
 SELECT message_id INTO queued FROM app.live_job_schedules WHERE kind=task_kind AND operation_key=target AND generation=task_generation;
 IF FOUND THEN RETURN queued; END IF;
 IF EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held) OR NOT EXISTS(
  SELECT 1 FROM app.live_job_candidates(true,true,true) c WHERE c.kind=task_kind AND c.operation_key=target AND c.generation=task_generation)
 THEN RAISE EXCEPTION 'live job unavailable'; END IF;
 SELECT pgmq.send('lawyerbano_jobs',jsonb_build_object('kind',task_kind,'operation_key',target::text)) INTO queued;
 INSERT INTO app.live_job_schedules(kind,operation_key,generation,message_id) VALUES(task_kind,target,task_generation,queued);
 RETURN queued;
END $$;
REVOKE ALL ON FUNCTION app.enqueue_live_job(text,uuid,bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.enqueue_live_job(text,uuid,bigint) TO lawyerbano_runtime;

CREATE OR REPLACE FUNCTION app.read_live_job(intake boolean,scheduling boolean,joining boolean)
RETURNS TABLE(msg_id bigint,read_count integer,message jsonb)
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 WITH available AS (
  SELECT q.msg_id FROM pgmq.q_lawyerbano_jobs q
  WHERE q.vt<=clock_timestamp() AND CASE q.message->>'kind'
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
REVOKE ALL ON FUNCTION app.read_live_job(boolean,boolean,boolean) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.read_live_job(boolean,boolean,boolean) TO lawyerbano_runtime;

CREATE OR REPLACE FUNCTION app.live_delivery_bound(id bigint,kind text,operation text) RETURNS boolean
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 SELECT ($2='live_webhook' AND EXISTS(SELECT 1 FROM app.live_webhook_queue q WHERE q.message_id=$1 AND q.receipt_id::text=$3))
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
 IF NOT app.check_live_delivery(id,delivery,kind,operation) THEN RETURN false; END IF;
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
 IF kind IN ('live_webhook','live_host','live_schedule','live_registration','live_permit_registration','live_recording') AND
  (NOT app.check_live_delivery(id,delivery,kind,operation) OR NOT EXISTS(SELECT 1 FROM app.live_delivery_attempts WHERE message_id=id AND read_count=delivery AND completed_at IS NOT NULL)) THEN RETURN false; END IF;
 RETURN pgmq.archive('lawyerbano_jobs',id);
END $$;
DROP FUNCTION app.read_live_job(boolean,boolean,boolean,boolean),app.discovery_delivery_ready(bigint),app.fail_discovery_delivery(bigint,integer,text,text,boolean);
ALTER TABLE app.live_job_schedules DISABLE TRIGGER live_job_schedule_immutable;
DELETE FROM app.live_job_schedules WHERE kind='live_media_prepare';
ALTER TABLE app.live_job_schedules ENABLE TRIGGER live_job_schedule_immutable;
ALTER TABLE app.live_job_schedules DROP CONSTRAINT live_job_schedules_kind_check, DROP CONSTRAINT live_job_schedules_check;
ALTER TABLE app.live_job_schedules ADD CONSTRAINT live_job_schedules_kind_check CHECK(kind IN('live_host','live_schedule','live_registration','live_permit_registration','live_recording')),
 ADD CONSTRAINT live_job_schedules_check CHECK(generation>=0 AND (kind='live_recording' OR generation=0 OR (kind='live_permit_registration' AND generation=1)));
DROP TABLE app.media_discovery_receipts,app.media_discovery_requests;
DROP FUNCTION app.validate_discovery_receipt();
