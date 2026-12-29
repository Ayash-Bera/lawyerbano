DROP FUNCTION app.enqueue_rate_cleanup(),app.read_job(),app.archive_job(bigint);
SELECT lawyerbano_bootstrap.drop_queue('lawyerbano_jobs');
DROP POLICY old_rate_delete ON app.rate_windows;
DROP POLICY job_read ON app.job_attempts;
DROP POLICY job_insert ON app.job_attempts;
DROP POLICY job_update ON app.job_attempts;
REVOKE DELETE ON app.rate_windows FROM lawyerbano_runtime;
REVOKE SELECT,INSERT,UPDATE ON app.job_attempts FROM lawyerbano_runtime;
