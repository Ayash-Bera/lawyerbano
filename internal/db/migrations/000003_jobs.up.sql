SELECT pgmq.create('lawyerbano_jobs');
-- PGMQ 1.5.1 omits the timestamp used by application queue readers.
ALTER TABLE pgmq.q_lawyerbano_jobs ADD COLUMN IF NOT EXISTS last_read_at timestamptz;
CREATE FUNCTION app.enqueue_rate_cleanup() RETURNS bigint
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 SELECT pgmq.send('lawyerbano_jobs',jsonb_build_object('kind','prune_rate_windows','operation_key','rate-cleanup:'||to_char(now() AT TIME ZONE 'UTC','YYYY-MM-DD-HH24')));
$$;
CREATE FUNCTION app.read_job() RETURNS TABLE(msg_id bigint,message jsonb)
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 SELECT msg_id,message FROM pgmq.read('lawyerbano_jobs',30,1);
$$;
CREATE FUNCTION app.archive_job(id bigint) RETURNS boolean
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 SELECT pgmq.archive('lawyerbano_jobs',id);
$$;
REVOKE ALL ON FUNCTION app.enqueue_rate_cleanup(),app.read_job(),app.archive_job(bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.enqueue_rate_cleanup(),app.read_job(),app.archive_job(bigint) TO lawyerbano_runtime;
GRANT SELECT,INSERT,UPDATE ON app.job_attempts TO lawyerbano_runtime;
CREATE POLICY job_read ON app.job_attempts FOR SELECT TO lawyerbano_runtime USING(true);
CREATE POLICY job_insert ON app.job_attempts FOR INSERT TO lawyerbano_runtime WITH CHECK(true);
CREATE POLICY job_update ON app.job_attempts FOR UPDATE TO lawyerbano_runtime USING(true) WITH CHECK(true);
GRANT DELETE ON app.rate_windows TO lawyerbano_runtime;
CREATE POLICY old_rate_delete ON app.rate_windows FOR DELETE TO lawyerbano_runtime USING(window_start<now()-interval '2 days');
