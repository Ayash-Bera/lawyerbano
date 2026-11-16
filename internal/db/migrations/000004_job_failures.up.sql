DROP FUNCTION app.read_job();
CREATE FUNCTION app.read_job() RETURNS TABLE(msg_id bigint,read_count integer,message jsonb)
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 SELECT msg_id,read_ct,message FROM pgmq.read('lawyerbano_jobs',30,1);
$$;
CREATE TABLE app.job_failures (
 msg_id bigint PRIMARY KEY,
 read_count integer NOT NULL CHECK(read_count>0),
 reason text NOT NULL CHECK(reason IN ('invalid_contract','handler_failed','retry_exhausted')),
 terminal boolean NOT NULL,
 recorded_at timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE app.job_failures ENABLE ROW LEVEL SECURITY;
CREATE FUNCTION app.fail_job(id bigint,delivery integer,code text,is_terminal boolean) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
 IF code NOT IN ('invalid_contract','handler_failed','retry_exhausted') OR delivery<1 THEN
  RAISE EXCEPTION 'invalid failure receipt';
 END IF;
 PERFORM 1 FROM pgmq.q_lawyerbano_jobs WHERE msg_id=id AND read_ct=delivery FOR UPDATE;
 IF NOT FOUND THEN RETURN false; END IF;
 INSERT INTO app.job_failures(msg_id,read_count,reason,terminal) VALUES(id,delivery,code,is_terminal)
 ON CONFLICT(msg_id) DO UPDATE SET read_count=EXCLUDED.read_count,reason=EXCLUDED.reason,terminal=EXCLUDED.terminal,recorded_at=now();
 IF is_terminal AND NOT pgmq.archive('lawyerbano_jobs',id) THEN
  RAISE EXCEPTION 'job archive failed';
 END IF;
 RETURN true;
END;
$$;
REVOKE ALL ON FUNCTION app.read_job(),app.fail_job(bigint,integer,text,boolean) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.read_job(),app.fail_job(bigint,integer,text,boolean) TO lawyerbano_runtime;
