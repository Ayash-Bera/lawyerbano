CREATE OR REPLACE FUNCTION app.read_live_job(intake boolean,scheduling boolean,joining boolean,discovery boolean)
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

CREATE OR REPLACE FUNCTION app.read_job() RETURNS TABLE(msg_id bigint,read_count integer,message jsonb)
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE item record;
BEGIN
 FOR item IN SELECT * FROM pgmq.read('lawyerbano_jobs',30,1) LOOP
  IF item.message->>'kind' IN ('finance_report','document_render','export_csv') THEN
   UPDATE pgmq.q_lawyerbano_jobs SET vt=clock_timestamp()+interval '90 seconds' WHERE pgmq.q_lawyerbano_jobs.msg_id=item.msg_id;
  END IF;
  RETURN QUERY SELECT item.msg_id,item.read_ct,item.message;
 END LOOP;
END $$;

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

CREATE OR REPLACE FUNCTION app.fail_job(id bigint,delivery integer,code text,is_terminal boolean) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE current_delivery integer; until_at timestamptz;
BEGIN
 IF code NOT IN ('invalid_contract','handler_failed','retry_exhausted') OR delivery<1 THEN RAISE EXCEPTION 'invalid failure receipt'; END IF;
 SELECT read_ct,vt INTO current_delivery,until_at FROM pgmq.q_lawyerbano_jobs WHERE msg_id=id FOR UPDATE;
 IF NOT FOUND OR current_delivery<>delivery OR until_at<=clock_timestamp() THEN RETURN false; END IF;
 INSERT INTO app.job_failures(msg_id,read_count,reason,terminal) VALUES(id,delivery,code,is_terminal)
 ON CONFLICT(msg_id) DO UPDATE SET read_count=EXCLUDED.read_count,reason=EXCLUDED.reason,terminal=EXCLUDED.terminal,recorded_at=clock_timestamp();
 IF is_terminal AND NOT pgmq.archive('lawyerbano_jobs',id) THEN RAISE EXCEPTION 'job archive failed'; END IF;
 RETURN true;
END;
$$;

DROP FUNCTION app.read_product_job(boolean,boolean,boolean,boolean,boolean);

DROP FUNCTION app.attachment_message_current(bigint,integer,text,text);
DROP FUNCTION app.attachment_delivery_retained(bigint,integer,text,text);
