CREATE FUNCTION app.claim_payment_delivery(id bigint,delivery integer,kind text,operation text) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE current_delivery integer; until_at timestamptz; body jsonb;
BEGIN
 SELECT read_ct,vt,message INTO current_delivery,until_at,body FROM pgmq.q_lawyerbano_jobs WHERE msg_id=id FOR UPDATE;
 IF NOT FOUND OR current_delivery<>delivery OR until_at<=clock_timestamp() OR kind NOT IN ('payment_event','payment_reconcile') OR body->>'kind'<>kind OR body->>'operation_key'<>operation THEN RETURN false; END IF;
 INSERT INTO app.job_attempts(operation_key,revision,lease_until) VALUES('payment-delivery:'||id,delivery,until_at)
 ON CONFLICT(operation_key) DO UPDATE SET revision=EXCLUDED.revision,lease_until=EXCLUDED.lease_until,completed_at=NULL WHERE app.job_attempts.revision<EXCLUDED.revision;
 RETURN EXISTS(SELECT 1 FROM app.job_attempts WHERE operation_key='payment-delivery:'||id AND revision=delivery AND lease_until>clock_timestamp());
END;
$$;
CREATE FUNCTION app.check_payment_delivery(id bigint,delivery integer) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE current_delivery integer; until_at timestamptz; attempt_revision bigint; attempt_until timestamptz;
BEGIN
 SELECT read_ct,vt INTO current_delivery,until_at FROM pgmq.q_lawyerbano_jobs WHERE msg_id=id FOR UPDATE;
 IF NOT FOUND THEN RETURN false; END IF;
 SELECT revision,lease_until INTO attempt_revision,attempt_until FROM app.job_attempts WHERE operation_key='payment-delivery:'||id FOR UPDATE;
 RETURN FOUND AND current_delivery=delivery AND attempt_revision=delivery AND until_at>clock_timestamp() AND attempt_until>clock_timestamp();
END;
$$;
DROP FUNCTION app.archive_job(bigint);
CREATE FUNCTION app.archive_job(id bigint,delivery integer) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE current_delivery integer; until_at timestamptz; kind text;
BEGIN
 SELECT read_ct,vt,message->>'kind' INTO current_delivery,until_at,kind FROM pgmq.q_lawyerbano_jobs WHERE msg_id=id FOR UPDATE;
 IF NOT FOUND OR current_delivery<>delivery OR until_at<=clock_timestamp() THEN RETURN false; END IF;
 IF kind IN ('payment_event','payment_reconcile') AND NOT EXISTS(SELECT 1 FROM app.job_attempts WHERE operation_key='payment-delivery:'||id AND revision=delivery AND completed_at IS NOT NULL) THEN RETURN false; END IF;
 RETURN pgmq.archive('lawyerbano_jobs',id);
END;
$$;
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
REVOKE ALL ON FUNCTION app.claim_payment_delivery(bigint,integer,text,text),app.check_payment_delivery(bigint,integer),app.archive_job(bigint,integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.claim_payment_delivery(bigint,integer,text,text),app.check_payment_delivery(bigint,integer),app.archive_job(bigint,integer) TO lawyerbano_runtime;
