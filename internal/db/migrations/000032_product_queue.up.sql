CREATE FUNCTION app.attachment_message_current(id bigint,delivery integer,kind text,operation text) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE q record; w app.attachment_work;
BEGIN
 SELECT read_ct,vt,message INTO q FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1 FOR UPDATE;
 IF NOT FOUND OR $2 IS NULL OR $2<1 OR $3 NOT IN ('attachment_finalize','attachment_scan')
  OR q.read_ct<>$2 OR q.message IS DISTINCT FROM jsonb_build_object('kind',$3,'operation_key',$4) THEN RETURN false; END IF;
 SELECT * INTO w FROM app.attachment_work WHERE message_id=$1 FOR UPDATE;
 RETURN FOUND AND w.id::text=$4 AND w.kind=$3 AND q.vt>clock_timestamp()
  AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held);
END;
$$;
REVOKE ALL ON FUNCTION app.attachment_message_current(bigint,integer,text,text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.attachment_message_current(bigint,integer,text,text) TO lawyerbano_runtime;

CREATE FUNCTION app.attachment_delivery_retained(id bigint,delivery integer,kind text,operation text) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE q record; w app.attachment_work; archived boolean:=false;
BEGIN
 SELECT read_ct,vt,message INTO q FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1 FOR UPDATE;
 IF NOT FOUND THEN
  archived:=true;
  SELECT read_ct,vt,message INTO q FROM pgmq.a_lawyerbano_jobs WHERE msg_id=$1 FOR SHARE;
  IF NOT FOUND THEN RETURN false; END IF;
 ELSIF EXISTS(SELECT 1 FROM pgmq.a_lawyerbano_jobs WHERE msg_id=$1) THEN RETURN false;
 END IF;
 IF $2 IS NULL OR $2<1 OR $3 NOT IN ('attachment_finalize','attachment_scan') OR q.read_ct<>$2
  OR q.message IS DISTINCT FROM jsonb_build_object('kind',$3,'operation_key',$4) THEN RETURN false; END IF;
 SELECT * INTO w FROM app.attachment_work WHERE message_id=$1 FOR UPDATE;
 IF NOT FOUND OR w.id::text IS DISTINCT FROM $4 OR w.kind IS DISTINCT FROM $3 THEN RETURN false; END IF;
 IF archived AND (w.completed_at IS NULL OR NOT app.attachment_effect_complete(w.id)) THEN RETURN false; END IF;
 IF w.terminal_delivery IS NOT NULL THEN
  IF w.kind<>'attachment_scan' OR w.state<>'held' OR w.reason<>'scan_retry_exhausted'
   OR w.terminal_delivery<>$2 OR w.completed_at IS NULL OR NOT app.attachment_effect_complete(w.id) THEN RETURN false; END IF;
 ELSIF archived OR w.read_count=$2 THEN
  IF w.read_count<>$2 OR $2>5 OR w.lease_generation<=0 OR w.lease_until IS NULL OR w.deadline_at IS NULL
   OR w.lease_until<=clock_timestamp() OR w.deadline_at<=clock_timestamp() OR w.state='held' THEN RETURN false; END IF;
 -- An unclaimed delivery may retain a failure receipt, but cannot acknowledge an effect.
 ELSIF w.read_count>$2 THEN RETURN false;
 END IF;
 RETURN q.vt>clock_timestamp() AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held);
END $$;
REVOKE ALL ON FUNCTION app.attachment_delivery_retained(bigint,integer,text,text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.attachment_delivery_retained(bigint,integer,text,text) TO lawyerbano_runtime;

CREATE FUNCTION app.read_product_job(intake boolean,scheduling boolean,joining boolean,discovery boolean,attachments boolean)
RETURNS TABLE(msg_id bigint,read_count integer,message jsonb)
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 WITH available AS (
  SELECT q.msg_id FROM pgmq.q_lawyerbano_jobs q
  LEFT JOIN app.attachment_work w ON w.message_id=q.msg_id
  WHERE q.vt<=clock_timestamp() AND CASE
   WHEN w.id IS NOT NULL OR q.message->>'kind' IN ('attachment_finalize','attachment_scan','attachment_cleanup')
   THEN $5 IS TRUE AND w.kind IN ('attachment_finalize','attachment_scan')
    AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held)
    AND NOT EXISTS(SELECT 1 FROM app.job_failures f WHERE f.msg_id=q.msg_id AND f.terminal AND f.reason='invalid_contract')
    AND (w.kind='attachment_scan' OR NOT EXISTS(SELECT 1 FROM app.job_failures f WHERE f.msg_id=q.msg_id AND f.terminal))
   ELSE CASE q.message->>'kind'
    WHEN 'live_media_prepare' THEN $1 IS TRUE AND $4 IS TRUE AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held)
    WHEN 'live_webhook' THEN $1 IS TRUE AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held)
    WHEN 'live_recording' THEN $1 IS TRUE AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held)
    WHEN 'live_host' THEN $1 IS TRUE AND $2 IS TRUE AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held)
    WHEN 'live_schedule' THEN $1 IS TRUE AND $2 IS TRUE AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held)
    WHEN 'live_registration' THEN $1 IS TRUE AND $2 IS TRUE AND $3 IS TRUE AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held)
    WHEN 'live_permit_registration' THEN $1 IS TRUE AND $2 IS TRUE AND $3 IS TRUE AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held)
    ELSE true END END
  ORDER BY q.msg_id LIMIT 1 FOR UPDATE OF q SKIP LOCKED
 ), selected AS (
  UPDATE pgmq.q_lawyerbano_jobs q SET last_read_at=clock_timestamp(),
   vt=clock_timestamp()+CASE WHEN q.message->>'kind' IN ('finance_report','document_render','export_csv') THEN interval '90 seconds' ELSE interval '30 seconds' END,
   read_ct=q.read_ct+1 FROM available a WHERE q.msg_id=a.msg_id
  RETURNING q.msg_id,q.read_ct,q.message
 ) SELECT selected.msg_id,selected.read_ct,selected.message FROM selected;
$$;
REVOKE ALL ON FUNCTION app.read_product_job(boolean,boolean,boolean,boolean,boolean) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.read_product_job(boolean,boolean,boolean,boolean,boolean) TO lawyerbano_runtime;

CREATE OR REPLACE FUNCTION app.read_live_job(intake boolean,scheduling boolean,joining boolean,discovery boolean)
RETURNS TABLE(msg_id bigint,read_count integer,message jsonb)
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 SELECT * FROM app.read_product_job($1,$2,$3,$4,false);
$$;

CREATE OR REPLACE FUNCTION app.read_job() RETURNS TABLE(msg_id bigint,read_count integer,message jsonb)
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 WITH available AS (
  SELECT q.msg_id FROM pgmq.q_lawyerbano_jobs q WHERE q.vt<=clock_timestamp()
   AND coalesce(q.message->>'kind','') NOT IN ('attachment_finalize','attachment_scan','attachment_cleanup')
   AND NOT EXISTS(SELECT 1 FROM app.attachment_work w WHERE w.message_id=q.msg_id)
  ORDER BY q.msg_id LIMIT 1 FOR UPDATE SKIP LOCKED
 ), selected AS (
  UPDATE pgmq.q_lawyerbano_jobs q SET last_read_at=clock_timestamp(),
   vt=clock_timestamp()+CASE WHEN q.message->>'kind' IN ('finance_report','document_render','export_csv') THEN interval '90 seconds' ELSE interval '30 seconds' END,
   read_ct=q.read_ct+1 FROM available a WHERE q.msg_id=a.msg_id
  RETURNING q.msg_id,q.read_ct,q.message
 ) SELECT selected.msg_id,selected.read_ct,selected.message FROM selected;
$$;

CREATE OR REPLACE FUNCTION app.archive_job(id bigint,delivery integer) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE current_delivery integer; until_at timestamptz; kind text; operation text; body jsonb; attachment boolean;
BEGIN
 PERFORM app.lock_recovery_epoch();
 SELECT read_ct,vt,message INTO current_delivery,until_at,body FROM pgmq.q_lawyerbano_jobs WHERE msg_id=id FOR UPDATE;
 IF NOT FOUND OR delivery IS NULL OR current_delivery<>delivery OR until_at<=clock_timestamp() THEN RETURN false; END IF;
 kind:=body->>'kind'; operation:=body->>'operation_key';
 attachment:=coalesce(kind IN ('attachment_finalize','attachment_scan','attachment_cleanup'),false)
  OR EXISTS(SELECT 1 FROM app.attachment_work WHERE message_id=$1);
 IF attachment AND app.attachment_delivery_completed(id,delivery,kind,operation) IS NOT TRUE THEN RETURN false; END IF;
 IF kind IN ('payment_event','payment_reconcile','finance_report','document_render','export_csv') AND NOT EXISTS(SELECT 1 FROM app.job_attempts WHERE operation_key='payment-delivery:'||id AND revision=delivery AND completed_at IS NOT NULL) THEN RETURN false; END IF;
 IF kind IN ('live_webhook','live_host','live_schedule','live_registration','live_permit_registration','live_recording','live_media_prepare') AND
  (NOT app.check_live_delivery(id,delivery,kind,operation) OR NOT EXISTS(SELECT 1 FROM app.live_delivery_attempts WHERE message_id=id AND read_count=delivery AND completed_at IS NOT NULL)) THEN RETURN false; END IF;
 IF kind='live_media_prepare' AND NOT app.discovery_delivery_ready(id) THEN RETURN false; END IF;
 IF NOT EXISTS(SELECT 1 FROM pgmq.q_lawyerbano_jobs q WHERE q.msg_id=id AND q.read_ct=delivery AND q.message=body AND q.vt>clock_timestamp())
  OR (attachment AND app.attachment_message_current(id,delivery,kind,operation) IS NOT TRUE) THEN RETURN false; END IF;
 BEGIN
  IF NOT pgmq.archive('lawyerbano_jobs',id) THEN RETURN false; END IF;
  IF until_at<=clock_timestamp() OR (attachment AND app.attachment_delivery_retained(id,delivery,kind,operation) IS NOT TRUE)
  THEN RAISE EXCEPTION 'archive lease expired' USING ERRCODE='P0004'; END IF;
  RETURN true;
 EXCEPTION WHEN SQLSTATE 'P0004' THEN RETURN false;
 END;
END $$;

CREATE OR REPLACE FUNCTION app.fail_job(id bigint,delivery integer,code text,is_terminal boolean) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE current_delivery integer; until_at timestamptz; body jsonb; attachment boolean; completed boolean:=false;
BEGIN
 IF code IS NULL OR code NOT IN ('invalid_contract','handler_failed','retry_exhausted') OR delivery IS NULL OR delivery<1 OR is_terminal IS NULL THEN RAISE EXCEPTION 'invalid failure receipt'; END IF;
 PERFORM app.lock_recovery_epoch();
 SELECT read_ct,vt,message INTO current_delivery,until_at,body FROM pgmq.q_lawyerbano_jobs WHERE msg_id=id FOR UPDATE;
 IF NOT FOUND OR current_delivery<>delivery OR until_at<=clock_timestamp() THEN RETURN false; END IF;
 attachment:=coalesce(body->>'kind' IN ('attachment_finalize','attachment_scan','attachment_cleanup'),false)
  OR EXISTS(SELECT 1 FROM app.attachment_work WHERE message_id=$1);
 IF attachment AND EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held) THEN RETURN false; END IF;
 IF attachment AND is_terminal THEN
  completed:=app.attachment_delivery_completed(id,delivery,body->>'kind',body->>'operation_key');
 END IF;
 BEGIN
  INSERT INTO app.job_failures(msg_id,read_count,reason,terminal) VALUES(id,delivery,code,is_terminal)
  ON CONFLICT(msg_id) DO UPDATE SET read_count=EXCLUDED.read_count,reason=EXCLUDED.reason,terminal=EXCLUDED.terminal,recorded_at=clock_timestamp();
  IF NOT EXISTS(SELECT 1 FROM pgmq.q_lawyerbano_jobs q WHERE q.msg_id=id AND q.read_ct=delivery AND q.message=body AND q.vt>clock_timestamp())
   OR (attachment AND EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held))
  THEN RAISE EXCEPTION 'failure lease expired' USING ERRCODE='P0004'; END IF;
  IF is_terminal AND (NOT attachment OR completed IS TRUE) THEN
   IF attachment THEN
    IF app.archive_job(id,delivery) IS NOT TRUE THEN RAISE EXCEPTION 'failure archive expired' USING ERRCODE='P0004'; END IF;
   ELSIF NOT pgmq.archive('lawyerbano_jobs',id) THEN RAISE EXCEPTION 'job archive failed';
   END IF;
  END IF;
  IF until_at<=clock_timestamp() OR (attachment AND EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held))
   OR (attachment AND code<>'invalid_contract' AND app.attachment_delivery_retained(id,delivery,body->>'kind',body->>'operation_key') IS NOT TRUE)
  THEN RAISE EXCEPTION 'failure lease expired' USING ERRCODE='P0004'; END IF;
  RETURN true;
 EXCEPTION WHEN SQLSTATE 'P0004' THEN RETURN false;
 END;
END $$;
