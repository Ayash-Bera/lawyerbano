CREATE OR REPLACE FUNCTION app.archive_job(id bigint,delivery integer) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE current_delivery integer; until_at timestamptz; kind text;
BEGIN
 SELECT read_ct,vt,message->>'kind' INTO current_delivery,until_at,kind FROM pgmq.q_lawyerbano_jobs WHERE msg_id=id FOR UPDATE;
 IF NOT FOUND OR current_delivery<>delivery OR until_at<=clock_timestamp() THEN RETURN false; END IF;
 IF kind IN ('payment_event','payment_reconcile','finance_report','document_render','export_csv') AND NOT EXISTS(SELECT 1 FROM app.job_attempts WHERE operation_key='payment-delivery:'||id AND revision=delivery AND completed_at IS NOT NULL) THEN RETURN false; END IF;
 RETURN pgmq.archive('lawyerbano_jobs',id);
END $$;
DROP FUNCTION app.read_live_job(boolean,boolean,boolean),app.complete_live_delivery(bigint,integer,text,text),app.check_live_delivery(bigint,integer,text,text),app.claim_live_delivery(bigint,integer,text,text),app.live_delivery_bound(bigint,text,text);
DROP FUNCTION app.enqueue_live_job(text,uuid,bigint),app.live_job_candidates(boolean,boolean,boolean);
DROP TABLE app.live_delivery_attempts,app.live_job_schedules;
