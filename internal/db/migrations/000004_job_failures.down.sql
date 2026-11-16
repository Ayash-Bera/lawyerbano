DROP FUNCTION app.fail_job(bigint,integer,text,boolean);
DROP TABLE app.job_failures;
DROP FUNCTION app.read_job();
CREATE FUNCTION app.read_job() RETURNS TABLE(msg_id bigint,message jsonb)
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 SELECT msg_id,message FROM pgmq.read('lawyerbano_jobs',30,1);
$$;
REVOKE ALL ON FUNCTION app.read_job() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.read_job() TO lawyerbano_runtime;
