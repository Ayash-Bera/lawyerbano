CREATE TABLE app.live_job_schedules (
 kind text NOT NULL CHECK(kind IN ('live_host','live_schedule','live_registration','live_permit_registration','live_recording')),
 operation_key uuid NOT NULL,
 generation bigint NOT NULL CHECK(generation>=0 AND (kind='live_recording' OR generation=0 OR (kind='live_permit_registration' AND generation=1))),
 message_id bigint UNIQUE NOT NULL CHECK(message_id>0),
 scheduled_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(kind,operation_key,generation)
);
CREATE TRIGGER live_job_schedule_immutable BEFORE UPDATE OR DELETE ON app.live_job_schedules
 FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();
CREATE TABLE app.live_delivery_attempts (
 message_id bigint PRIMARY KEY CHECK(message_id>0),
 read_count integer NOT NULL CHECK(read_count BETWEEN 1 AND 5),
 lease_until timestamptz NOT NULL,
 completed_at timestamptz
);
ALTER TABLE app.live_job_schedules ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.live_delivery_attempts ENABLE ROW LEVEL SECURITY;
CREATE POLICY live_job_schedule_backend ON app.live_job_schedules FOR SELECT TO lawyerbano_runtime USING(true);
CREATE POLICY live_delivery_backend ON app.live_delivery_attempts FOR SELECT TO lawyerbano_runtime USING(true);
GRANT SELECT ON app.live_job_schedules,app.live_delivery_attempts TO lawyerbano_runtime;

CREATE FUNCTION app.live_job_candidates(intake boolean,scheduling boolean,joining boolean)
RETURNS TABLE(kind text,operation_key uuid,generation bigint)
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 SELECT 'live_host'::text,r.operation_id,0::bigint FROM app.host_requests r
 JOIN app.host_heads h ON h.host_id=r.host_id AND h.operation_id=r.operation_id
 JOIN app.host_accounts a ON a.id=r.host_id AND a.request_id=r.operation_id AND a.revision=r.revision
 JOIN app.live_operations o ON o.id=r.operation_id
 WHERE $1 AND $2 AND o.state='confirmed' AND o.kind='host_change'
  AND convert_from(o.result_body,'UTF8')::jsonb->'data'=convert_from(r.body,'UTF8')::jsonb
  AND convert_from(r.body,'UTF8')::jsonb->'Change'->>'enabled'='true'
  AND NOT EXISTS(SELECT 1 FROM app.host_fact_heads f WHERE f.request_id=r.operation_id)
 UNION ALL
 SELECT 'live_schedule',r.operation_id,0 FROM app.schedule_requests r
 JOIN app.class_heads h ON h.class_id=r.class_id AND h.operation_id=r.operation_id
 JOIN app.classes c ON c.id=r.class_id AND c.request_id=r.operation_id AND c.revision=r.revision
 JOIN app.live_operations o ON o.id=r.operation_id
 WHERE $1 AND $2 AND o.state='confirmed' AND o.kind='schedule_change'
  AND convert_from(o.result_body,'UTF8')::jsonb->'data'=convert_from(r.body,'UTF8')::jsonb
  AND NOT EXISTS(SELECT 1 FROM app.schedule_result_heads f WHERE f.request_id=r.operation_id)
 UNION ALL
 SELECT 'live_registration',r.operation_id,0 FROM app.live_registration_requests r
 JOIN app.live_registration_heads h ON h.binding_id=r.binding_id AND h.request_id=r.operation_id
 JOIN app.classes c ON c.id=r.class_id AND c.revision=r.revision AND c.state='scheduled'
 JOIN app.live_operations o ON o.id=r.operation_id
 WHERE $1 AND $2 AND $3 AND o.state='confirmed' AND o.kind='registration_request'
  AND convert_from(o.result_body,'UTF8')::jsonb->'data'=convert_from(r.body,'UTF8')::jsonb
  AND NOT EXISTS(SELECT 1 FROM app.live_registration_result_heads f WHERE f.request_id=r.operation_id)
  AND NOT EXISTS(SELECT 1 FROM app.live_registration_permits p WHERE p.request_id=r.operation_id)
 UNION ALL
 SELECT 'live_permit_registration',p.operation_id,stage.n FROM app.live_permit_requests p
 JOIN app.classes c ON c.id=p.class_id AND c.revision=p.revision AND c.state='scheduled'
 JOIN app.live_operations o ON o.id=p.operation_id
 CROSS JOIN (VALUES(0::bigint),(1::bigint)) stage(n)
 WHERE $1 AND $2 AND $3 AND p.purpose='join' AND p.issued_at<=clock_timestamp() AND p.expires_at>clock_timestamp()
  AND o.state='confirmed' AND o.kind='permit_issue'
  AND convert_from(o.result_body,'UTF8')::jsonb->'data'=convert_from(p.body,'UTF8')::jsonb
  AND NOT EXISTS(SELECT 1 FROM app.live_permit_consumptions u WHERE u.permit_id=p.operation_id)
  AND ((stage.n=0 AND NOT EXISTS(SELECT 1 FROM app.live_registration_permits rp WHERE rp.permit_id=p.operation_id))
   OR (stage.n=1 AND EXISTS(SELECT 1 FROM app.live_registration_permits rp
    JOIN app.live_registration_requests r ON r.operation_id=rp.request_id
    JOIN app.live_registration_heads h ON h.binding_id=r.binding_id AND h.request_id=r.operation_id
    JOIN app.live_operations ro ON ro.id=r.operation_id AND ro.state='confirmed'
    JOIN app.live_registration_result_heads rh ON rh.request_id=r.operation_id
    JOIN app.live_registration_results rr ON rr.operation_id=rh.operation_id AND rr.request_id=r.operation_id
    JOIN app.live_operations result ON result.id=rr.operation_id AND result.state='confirmed'
    WHERE rp.permit_id=p.operation_id AND r.class_id=p.class_id AND r.revision=p.revision AND r.target_id=p.account_id
     AND convert_from(r.body,'UTF8')::jsonb->>'PermitID'=p.operation_id::text
     AND convert_from(r.body,'UTF8')::jsonb->'Work'->>'Action'='create'
     AND convert_from(ro.result_body,'UTF8')::jsonb->'data'=convert_from(r.body,'UTF8')::jsonb
     AND convert_from(result.result_body,'UTF8')::jsonb->'data'=convert_from(rr.body,'UTF8')::jsonb
     AND convert_from(rr.body,'UTF8')::jsonb->'Result'->>'Outcome'='pending')))
 UNION ALL
 SELECT 'live_recording',c.id,floor(extract(epoch FROM clock_timestamp())/60)::bigint FROM app.classes c
 JOIN app.class_heads h ON h.class_id=c.id AND h.operation_id=c.request_id
 WHERE $1 AND c.state='scheduled' AND c.provider_meeting_id<>'';
$$;
REVOKE ALL ON FUNCTION app.live_job_candidates(boolean,boolean,boolean) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.live_job_candidates(boolean,boolean,boolean) TO lawyerbano_runtime;

CREATE FUNCTION app.enqueue_live_job(task_kind text,target uuid,task_generation bigint) RETURNS bigint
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

CREATE FUNCTION app.read_live_job(intake boolean,scheduling boolean,joining boolean)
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

CREATE FUNCTION app.live_delivery_bound(id bigint,kind text,operation text) RETURNS boolean
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 SELECT ($2='live_webhook' AND EXISTS(SELECT 1 FROM app.live_webhook_queue q WHERE q.message_id=$1 AND q.receipt_id::text=$3))
 OR ($2 IN ('live_host','live_schedule','live_registration','live_permit_registration','live_recording')
 AND EXISTS(SELECT 1 FROM app.live_job_schedules s WHERE s.message_id=$1 AND s.kind=$2 AND s.operation_key::text=$3));
$$;
CREATE FUNCTION app.claim_live_delivery(id bigint,delivery integer,kind text,operation text) RETURNS timestamptz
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
CREATE FUNCTION app.check_live_delivery(id bigint,delivery integer,kind text,operation text) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE current_delivery integer; until_at timestamptz; body jsonb; attempt_delivery integer; attempt_until timestamptz;
BEGIN
 SELECT read_ct,vt,message INTO current_delivery,until_at,body FROM pgmq.q_lawyerbano_jobs WHERE msg_id=id FOR UPDATE;
 IF NOT FOUND OR current_delivery<>delivery OR kind IS NULL OR operation IS NULL
  OR body<>jsonb_build_object('kind',kind,'operation_key',operation) OR NOT app.live_delivery_bound(id,kind,operation) THEN RETURN false; END IF;
 SELECT read_count,lease_until INTO attempt_delivery,attempt_until FROM app.live_delivery_attempts WHERE message_id=id FOR UPDATE;
 RETURN FOUND AND delivery BETWEEN 1 AND 5 AND attempt_delivery=delivery AND until_at>clock_timestamp() AND attempt_until>clock_timestamp();
END $$;
CREATE FUNCTION app.complete_live_delivery(id bigint,delivery integer,kind text,operation text) RETURNS boolean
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
