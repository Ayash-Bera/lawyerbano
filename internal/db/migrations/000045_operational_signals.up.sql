CREATE TABLE app.operational_observations (
 signal text NOT NULL,
 component text NOT NULL,
 value bigint NOT NULL CHECK(value BETWEEN 0 AND 9007199254740991),
 observed_at timestamptz NOT NULL CHECK(observed_at >= '2000-01-01 UTC' AND observed_at < '10000-01-01 UTC'),
 complete boolean NOT NULL,
 PRIMARY KEY(signal,component),
 CHECK ((signal='worker_heartbeat' AND component IN ('main','scanner','transcode','push') AND value=1)
 OR (signal IN ('queue_age_seconds','queue_failures') AND component='main')
 OR (signal IN ('payment_uncertainty','refund_uncertainty','recording_missing','scanner_backlog','attendance_review','push_failures','storage_used_bytes','cost_used_minor') AND component='platform'))
);
ALTER TABLE app.operational_observations ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.operational_observations FORCE ROW LEVEL SECURITY;
REVOKE ALL ON app.operational_observations FROM PUBLIC;
GRANT SELECT,INSERT ON app.operational_observations TO lawyerbano_runtime;
GRANT UPDATE(value,observed_at,complete) ON app.operational_observations TO lawyerbano_runtime;
CREATE POLICY operational_read ON app.operational_observations FOR SELECT TO lawyerbano_runtime USING(true);
CREATE POLICY operational_insert ON app.operational_observations FOR INSERT TO lawyerbano_runtime WITH CHECK(true);
CREATE POLICY operational_update ON app.operational_observations FOR UPDATE TO lawyerbano_runtime USING(true) WITH CHECK(true);

CREATE FUNCTION app.protect_operational_observation() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF NEW.observed_at>clock_timestamp() THEN
  RAISE EXCEPTION 'future operational observation';
 END IF;
 IF TG_OP='UPDATE' AND (NEW.signal<>OLD.signal OR NEW.component<>OLD.component OR NEW.observed_at<OLD.observed_at
  OR (NEW.observed_at=OLD.observed_at AND (NEW.value<>OLD.value OR (NOT OLD.complete AND NEW.complete)))) THEN
  RAISE EXCEPTION 'operational observation conflict';
 END IF;
 RETURN NEW;
END;
$$;
REVOKE ALL ON FUNCTION app.protect_operational_observation() FROM PUBLIC;
CREATE TRIGGER operational_observation_guard BEFORE INSERT OR UPDATE ON app.operational_observations
 FOR EACH ROW EXECUTE FUNCTION app.protect_operational_observation();

CREATE FUNCTION app.operational_queue_sample()
RETURNS TABLE(oldest_seconds bigint,failures_last_15m bigint,observed_at timestamptz,complete boolean)
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 WITH measured AS MATERIALIZED (SELECT clock_timestamp() AS at),
 queue_sample AS MATERIALIZED (SELECT enqueued_at FROM pgmq.q_lawyerbano_jobs ORDER BY msg_id LIMIT 10001),
 failure_sample AS MATERIALIZED (SELECT recorded_at FROM app.job_failures,measured WHERE recorded_at>=measured.at-interval '15 minutes' LIMIT 10001)
 SELECT greatest(0,coalesce(floor(extract(epoch FROM measured.at-(SELECT min(enqueued_at) FROM queue_sample)))::bigint,0)),
  (SELECT count(*) FROM failure_sample),measured.at,
  (SELECT count(*)<=10000 FROM queue_sample) AND (SELECT count(*)<=10000 FROM failure_sample)
  AND NOT EXISTS(SELECT 1 FROM queue_sample WHERE enqueued_at>measured.at)
  AND NOT EXISTS(SELECT 1 FROM failure_sample WHERE recorded_at>measured.at)
 FROM measured;
$$;
REVOKE ALL ON FUNCTION app.operational_queue_sample() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.operational_queue_sample() TO lawyerbano_runtime;
