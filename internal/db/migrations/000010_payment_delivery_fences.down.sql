DROP FUNCTION app.claim_payment_delivery(bigint,integer,text,text),app.check_payment_delivery(bigint,integer),app.archive_job(bigint,integer);
CREATE FUNCTION app.archive_job(id bigint) RETURNS boolean
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 SELECT pgmq.archive('lawyerbano_jobs',id);
$$;
REVOKE ALL ON FUNCTION app.archive_job(bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.archive_job(bigint) TO lawyerbano_runtime;
