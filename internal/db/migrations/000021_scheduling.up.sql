CREATE TABLE app.host_requests (
 operation_id uuid PRIMARY KEY REFERENCES app.live_operations(id),
 host_id uuid NOT NULL, revision bigint NOT NULL CHECK(revision>0),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 32768)
);
CREATE INDEX host_requests_host ON app.host_requests(host_id,revision);
CREATE TABLE app.host_heads (
 host_id uuid PRIMARY KEY, operation_id uuid NOT NULL UNIQUE REFERENCES app.host_requests(operation_id)
);
CREATE TABLE app.host_observations (
 operation_id uuid PRIMARY KEY REFERENCES app.live_operations(id),
 request_id uuid NOT NULL UNIQUE REFERENCES app.host_requests(operation_id),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 8192)
);
CREATE TABLE app.host_fact_heads (
 request_id uuid PRIMARY KEY REFERENCES app.host_requests(operation_id),
 operation_id uuid NOT NULL UNIQUE REFERENCES app.live_operations(id)
);
CREATE TABLE app.host_readiness (
 operation_id uuid PRIMARY KEY REFERENCES app.live_operations(id),
 request_id uuid NOT NULL REFERENCES app.host_requests(operation_id),
 provider_capacity integer CHECK(provider_capacity BETWEEN 1 AND 100000),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 8192)
);
CREATE INDEX host_readiness_request ON app.host_readiness(request_id);
CREATE TABLE app.host_accounts (
 id uuid PRIMARY KEY, account_id uuid NOT NULL UNIQUE REFERENCES app.accounts(id),
 provider_user_id text NOT NULL UNIQUE CHECK(octet_length(provider_user_id) BETWEEN 1 AND 256),
 revision bigint NOT NULL CHECK(revision>0),
 request_id uuid NOT NULL UNIQUE REFERENCES app.host_requests(operation_id),
 observation_id uuid REFERENCES app.host_observations(operation_id),
 readiness_id uuid REFERENCES app.host_readiness(operation_id)
);
CREATE INDEX host_accounts_observation ON app.host_accounts(observation_id);
CREATE INDEX host_accounts_readiness ON app.host_accounts(readiness_id);

CREATE TABLE app.schedule_requests (
 operation_id uuid PRIMARY KEY REFERENCES app.live_operations(id),
 class_id uuid NOT NULL, revision bigint NOT NULL CHECK(revision>0),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 65536)
);
CREATE INDEX schedule_requests_class ON app.schedule_requests(class_id,revision);
CREATE TABLE app.class_heads (
 class_id uuid PRIMARY KEY, operation_id uuid NOT NULL REFERENCES app.schedule_requests(operation_id)
);
CREATE INDEX class_heads_request ON app.class_heads(operation_id);
CREATE TABLE app.class_revisions (
 class_id uuid NOT NULL, revision bigint NOT NULL CHECK(revision>0),
 request_id uuid NOT NULL REFERENCES app.schedule_requests(operation_id),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 65536),
 PRIMARY KEY(class_id,revision)
);
CREATE INDEX class_revisions_request ON app.class_revisions(request_id);
CREATE TABLE app.schedule_dispatches (
 mutation_id uuid PRIMARY KEY REFERENCES app.schedule_requests(operation_id),
 request_id uuid NOT NULL REFERENCES app.schedule_requests(operation_id),
 operation_id uuid NOT NULL UNIQUE REFERENCES app.live_operations(id),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 65536)
);
CREATE INDEX schedule_dispatches_request ON app.schedule_dispatches(request_id);
CREATE TABLE app.schedule_results (
 operation_id uuid PRIMARY KEY REFERENCES app.live_operations(id),
 request_id uuid NOT NULL UNIQUE REFERENCES app.schedule_requests(operation_id),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 32768)
);
CREATE TABLE app.schedule_result_heads (
 request_id uuid PRIMARY KEY REFERENCES app.schedule_requests(operation_id),
 operation_id uuid NOT NULL UNIQUE REFERENCES app.live_operations(id)
);
CREATE TABLE app.classes (
 id uuid PRIMARY KEY, course_id uuid NOT NULL REFERENCES app.courses(id), batch_id uuid NOT NULL,
 revision bigint NOT NULL, request_id uuid NOT NULL REFERENCES app.schedule_requests(operation_id),
 state text NOT NULL CHECK(state IN('provisioning','scheduled','held','reconciliation_pending','canceled','replaced')),
 provider_meeting_id text NOT NULL DEFAULT '' CHECK(octet_length(provider_meeting_id)<=256),
 result_id uuid REFERENCES app.schedule_results(operation_id),
 replaces_id uuid REFERENCES app.classes(id),replacement_id uuid REFERENCES app.classes(id),
 ever_held boolean NOT NULL DEFAULT false,
 FOREIGN KEY(batch_id,course_id) REFERENCES app.batches(id,course_id),
 FOREIGN KEY(id,revision) REFERENCES app.class_revisions(class_id,revision)
);
CREATE INDEX classes_batch ON app.classes(batch_id,id);
CREATE INDEX classes_course ON app.classes(course_id,id);
CREATE INDEX classes_request ON app.classes(request_id);
CREATE INDEX classes_result ON app.classes(result_id);
CREATE INDEX classes_replaces ON app.classes(replaces_id);
CREATE INDEX classes_replacement ON app.classes(replacement_id);
CREATE TABLE app.schedule_reservations (
 request_id uuid NOT NULL REFERENCES app.schedule_requests(operation_id),
 class_id uuid NOT NULL, resource_kind text NOT NULL CHECK(resource_kind IN('host','person')),
 resource_id uuid NOT NULL, starts_at timestamptz NOT NULL, ends_at timestamptz NOT NULL,
 released_by uuid REFERENCES app.live_operations(id),
 PRIMARY KEY(request_id,resource_kind,resource_id),CHECK(ends_at>starts_at)
);
CREATE INDEX schedule_reservations_overlap ON app.schedule_reservations(resource_kind,resource_id,starts_at,ends_at);
CREATE INDEX schedule_reservations_class ON app.schedule_reservations(class_id,request_id);
CREATE INDEX schedule_reservations_release ON app.schedule_reservations(released_by);
CREATE FUNCTION app.protect_schedule_reservation() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF TG_OP='DELETE' OR OLD.released_by IS NOT NULL OR NEW.released_by IS NULL OR
 (NEW.request_id,NEW.class_id,NEW.resource_kind,NEW.resource_id,NEW.starts_at,NEW.ends_at)
 IS DISTINCT FROM (OLD.request_id,OLD.class_id,OLD.resource_kind,OLD.resource_id,OLD.starts_at,OLD.ends_at)
 THEN RAISE EXCEPTION 'invalid reservation transition'; END IF;
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION app.protect_schedule_reservation() FROM PUBLIC;
CREATE TRIGGER reservation_immutable BEFORE UPDATE OR DELETE ON app.schedule_reservations FOR EACH ROW EXECUTE FUNCTION app.protect_schedule_reservation();

CREATE FUNCTION app.protect_schedule_history() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN RAISE EXCEPTION 'schedule history is immutable'; END $$;
REVOKE ALL ON FUNCTION app.protect_schedule_history() FROM PUBLIC;
DO $$
DECLARE tab text;
BEGIN
 FOREACH tab IN ARRAY ARRAY['host_requests','host_observations','host_readiness','schedule_requests','class_revisions','schedule_dispatches','schedule_results'] LOOP
  EXECUTE format('CREATE TRIGGER immutable_history BEFORE UPDATE OR DELETE ON app.%I FOR EACH ROW EXECUTE FUNCTION app.protect_schedule_history()',tab);
 END LOOP;
 FOREACH tab IN ARRAY ARRAY['host_requests','host_heads','host_observations','host_fact_heads','host_readiness','host_accounts','schedule_requests','class_heads','class_revisions','schedule_dispatches','schedule_results','schedule_result_heads','classes','schedule_reservations'] LOOP
  EXECUTE format('ALTER TABLE app.%I ENABLE ROW LEVEL SECURITY',tab);
  EXECUTE format('CREATE POLICY runtime_schedule ON app.%I TO lawyerbano_runtime USING(true) WITH CHECK(true)',tab);
  EXECUTE format('GRANT SELECT,INSERT ON app.%I TO lawyerbano_runtime',tab);
  EXECUTE format('CREATE TRIGGER schedule_revision AFTER INSERT OR UPDATE ON app.%I FOR EACH ROW EXECUTE FUNCTION app.bump_live_revision()',tab);
 END LOOP;
END $$;
GRANT UPDATE(operation_id) ON app.host_heads TO lawyerbano_runtime;
GRANT UPDATE(account_id,provider_user_id,revision,request_id,observation_id,readiness_id) ON app.host_accounts TO lawyerbano_runtime;
GRANT UPDATE(operation_id) ON app.class_heads TO lawyerbano_runtime;
GRANT UPDATE(released_by) ON app.schedule_reservations TO lawyerbano_runtime;
GRANT UPDATE(revision,request_id,state,provider_meeting_id,result_id,replacement_id,ever_held) ON app.classes TO lawyerbano_runtime;
