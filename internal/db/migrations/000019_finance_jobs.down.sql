CREATE OR REPLACE FUNCTION app.read_job() RETURNS TABLE(msg_id bigint,read_count integer,message jsonb)
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 SELECT msg_id,read_ct,message FROM pgmq.read('lawyerbano_jobs',30,1);
$$;
CREATE OR REPLACE FUNCTION app.claim_payment_delivery(id bigint,delivery integer,kind text,operation text) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE current_delivery integer; until_at timestamptz; body jsonb;
BEGIN
 SELECT read_ct,vt,message INTO current_delivery,until_at,body FROM pgmq.q_lawyerbano_jobs WHERE msg_id=id FOR UPDATE;
 IF NOT FOUND OR current_delivery<>delivery OR until_at<=clock_timestamp() OR kind NOT IN ('payment_event','payment_reconcile') OR body->>'kind'<>kind OR body->>'operation_key'<>operation THEN RETURN false; END IF;
 INSERT INTO app.job_attempts(operation_key,revision,lease_until) VALUES('payment-delivery:'||id,delivery,until_at)
 ON CONFLICT(operation_key) DO UPDATE SET revision=EXCLUDED.revision,lease_until=EXCLUDED.lease_until,completed_at=NULL WHERE app.job_attempts.revision<EXCLUDED.revision;
 RETURN EXISTS(SELECT 1 FROM app.job_attempts WHERE operation_key='payment-delivery:'||id AND revision=delivery AND lease_until>clock_timestamp());
END $$;
CREATE OR REPLACE FUNCTION app.archive_job(id bigint,delivery integer) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE current_delivery integer; until_at timestamptz; kind text;
BEGIN
 SELECT read_ct,vt,message->>'kind' INTO current_delivery,until_at,kind FROM pgmq.q_lawyerbano_jobs WHERE msg_id=id FOR UPDATE;
 IF NOT FOUND OR current_delivery<>delivery OR until_at<=clock_timestamp() THEN RETURN false; END IF;
 IF kind IN ('payment_event','payment_reconcile') AND NOT EXISTS(SELECT 1 FROM app.job_attempts WHERE operation_key='payment-delivery:'||id AND revision=delivery AND completed_at IS NOT NULL) THEN RETURN false; END IF;
 RETURN pgmq.archive('lawyerbano_jobs',id);
END $$;
DROP FUNCTION app.enqueue_finance_job(text,uuid,uuid);
DROP TABLE app.finance_job_schedules;
