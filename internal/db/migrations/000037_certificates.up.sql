CREATE TABLE app.certificate_guard (
 singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton),
 revision bigint NOT NULL DEFAULT 1 CHECK(revision>0)
);
INSERT INTO app.certificate_guard(singleton) VALUES(true);

CREATE TABLE app.certificate_operations (
 id uuid PRIMARY KEY,
 kind text NOT NULL CHECK(kind IN('finalize','evaluate','render_reserve','render','revoke','reissue','correct_name')),
 actor_id uuid NOT NULL REFERENCES app.accounts(id),
 batch_id uuid NOT NULL REFERENCES app.batches(id),
 task_id uuid,
 request_hash bytea NOT NULL CHECK(octet_length(request_hash)=32),
 intent bytea NOT NULL CHECK(octet_length(intent) BETWEEN 1 AND 131072),
 source_epoch bigint NOT NULL CHECK(source_epoch>0),
 state text NOT NULL CHECK(state IN('prepared','applied','confirmed')),
 result bytea,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 admitted_at timestamptz NOT NULL,
 admission_until timestamptz NOT NULL,
 prepared_until timestamptz NOT NULL,
 CHECK(admission_until=admitted_at+interval '30 minutes' AND created_at>=admitted_at AND created_at<admission_until),
 CHECK(prepared_until>created_at AND prepared_until<=created_at+interval '2 minutes' AND prepared_until<=admission_until),
 CHECK((state='prepared')=(result IS NULL)),
 CHECK(result IS NULL OR octet_length(result) BETWEEN 1 AND 131072)
);
ALTER TABLE app.certificate_operations ADD CONSTRAINT certificate_operation_batch UNIQUE(id,batch_id);
CREATE INDEX certificate_operations_actor ON app.certificate_operations(actor_id,id);
CREATE INDEX certificate_operations_batch ON app.certificate_operations(batch_id,id);

CREATE TABLE app.certificate_curricula (
 batch_id uuid PRIMARY KEY REFERENCES app.batches(id),
 revision bigint NOT NULL DEFAULT 0 CHECK(revision>=0),
 head_id uuid,
 pending_operation uuid UNIQUE REFERENCES app.certificate_operations(id)
);
CREATE TABLE app.certificate_finalizations (
 id uuid PRIMARY KEY REFERENCES app.certificate_operations(id),
 batch_id uuid NOT NULL REFERENCES app.batches(id),
 course_id uuid NOT NULL REFERENCES app.courses(id),
 revision bigint NOT NULL CHECK(revision>0),
 parent_id uuid,
 curriculum_hash bytea NOT NULL CHECK(octet_length(curriculum_hash)=32),
 snapshot bytea NOT NULL CHECK(octet_length(snapshot) BETWEEN 1 AND 131072),
 snapshot_hash bytea NOT NULL CHECK(octet_length(snapshot_hash)=32),
 UNIQUE(batch_id,revision), UNIQUE(id,batch_id),
 FOREIGN KEY(batch_id,course_id) REFERENCES app.batches(id,course_id),
 FOREIGN KEY(id,batch_id) REFERENCES app.certificate_operations(id,batch_id),
 FOREIGN KEY(parent_id,batch_id) REFERENCES app.certificate_finalizations(id,batch_id)
);
ALTER TABLE app.certificate_curricula ADD CONSTRAINT certificate_curriculum_head FOREIGN KEY(head_id,batch_id) REFERENCES app.certificate_finalizations(id,batch_id);
CREATE INDEX certificate_finalizations_parent ON app.certificate_finalizations(parent_id);
CREATE INDEX certificate_finalizations_course ON app.certificate_finalizations(course_id);

ALTER TABLE app.purchase_enrollments ADD CONSTRAINT certificate_purchase_origin UNIQUE(student_id,batch_id,order_id);
CREATE TABLE app.certificate_families (
 id uuid PRIMARY KEY,
 student_id uuid NOT NULL,
 batch_id uuid NOT NULL,
 order_id uuid NOT NULL,
 kind text NOT NULL CHECK(kind='attendance_completion'),
 revision bigint NOT NULL DEFAULT 0 CHECK(revision>=0),
 head_id uuid,
 pending_operation uuid UNIQUE REFERENCES app.certificate_operations(id),
 UNIQUE(student_id,batch_id,kind), UNIQUE(id,student_id,batch_id,order_id), UNIQUE(id,student_id),
 FOREIGN KEY(student_id,batch_id,order_id) REFERENCES app.purchase_enrollments(student_id,batch_id,order_id)
);
CREATE INDEX certificate_families_batch ON app.certificate_families(batch_id,id);
CREATE INDEX certificate_families_order ON app.certificate_families(order_id);
CREATE TABLE app.certificate_acceptances (
 id uuid PRIMARY KEY REFERENCES app.certificate_operations(id),
 family_id uuid NOT NULL,
 student_id uuid NOT NULL,
 batch_id uuid NOT NULL,
 order_id uuid NOT NULL,
 finalization_id uuid NOT NULL,
 outcome text NOT NULL CHECK(outcome IN('qualifying','not_qualifying','pending')),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 131072),
 body_hash bytea NOT NULL CHECK(octet_length(body_hash)=32),
 UNIQUE(id,family_id),
 FOREIGN KEY(family_id,student_id,batch_id,order_id) REFERENCES app.certificate_families(id,student_id,batch_id,order_id),
 FOREIGN KEY(finalization_id,batch_id) REFERENCES app.certificate_finalizations(id,batch_id),
 FOREIGN KEY(id,batch_id) REFERENCES app.certificate_operations(id,batch_id)
);
CREATE INDEX certificate_acceptances_family ON app.certificate_acceptances(family_id,id);
CREATE INDEX certificate_acceptances_finalization ON app.certificate_acceptances(finalization_id,batch_id);
CREATE INDEX certificate_acceptances_purchase ON app.certificate_acceptances(student_id,batch_id,order_id);

CREATE TABLE app.certificate_issues (
 id uuid PRIMARY KEY,
 family_id uuid NOT NULL REFERENCES app.certificate_families(id),
 revision bigint NOT NULL CHECK(revision>0),
 acceptance_id uuid NOT NULL,
 operation_id uuid NOT NULL REFERENCES app.certificate_operations(id),
 previous_id uuid,
 serial text UNIQUE NOT NULL CHECK(serial ~ '^LB-C-[A-F0-9]{32}$'),
 public_id text UNIQUE NOT NULL CHECK(public_id ~ '^[A-Za-z0-9_-]{43}$'),
 snapshot bytea NOT NULL CHECK(octet_length(snapshot) BETWEEN 1 AND 262144),
 snapshot_hash bytea NOT NULL CHECK(octet_length(snapshot_hash)=32),
 issued_at timestamptz NOT NULL,
 record_until timestamptz NOT NULL,
 document_until timestamptz NOT NULL,
 public_until timestamptz NOT NULL,
 retention_policy text NOT NULL CHECK(length(retention_policy) BETWEEN 1 AND 80),
 UNIQUE(family_id,revision), UNIQUE(id,family_id), UNIQUE(id,operation_id),
 FOREIGN KEY(acceptance_id,family_id) REFERENCES app.certificate_acceptances(id,family_id),
 FOREIGN KEY(previous_id,family_id) REFERENCES app.certificate_issues(id,family_id),
 CHECK(operation_id=acceptance_id),
 CHECK(document_until<=record_until AND public_until<=record_until AND document_until>issued_at AND public_until>issued_at)
);
CREATE INDEX certificate_issues_acceptance ON app.certificate_issues(acceptance_id,family_id);
CREATE INDEX certificate_issues_previous ON app.certificate_issues(previous_id,family_id);
CREATE INDEX certificate_issues_operation ON app.certificate_issues(operation_id);
ALTER TABLE app.certificate_families ADD CONSTRAINT certificate_family_head FOREIGN KEY(head_id,id) REFERENCES app.certificate_issues(id,family_id);

CREATE TABLE app.certificate_status_history (
 id uuid PRIMARY KEY,
 issue_id uuid NOT NULL REFERENCES app.certificate_issues(id),
 operation_id uuid NOT NULL REFERENCES app.certificate_operations(id),
 status text NOT NULL CHECK(status IN('pending','valid','revoked','replaced','held')),
 revision bigint NOT NULL CHECK(revision BETWEEN 1 AND 4),
 previous_id uuid,
 reason text NOT NULL CHECK(length(reason)<=1000),
 source_ref text NOT NULL CHECK(length(source_ref)<=500),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 UNIQUE(issue_id,operation_id), UNIQUE(id,issue_id,status,revision), UNIQUE(id,issue_id), UNIQUE(issue_id,revision),
 FOREIGN KEY(previous_id,issue_id) REFERENCES app.certificate_status_history(id,issue_id),
 CHECK((revision=1)=(previous_id IS NULL))
);
CREATE INDEX certificate_status_operation ON app.certificate_status_history(operation_id);
CREATE INDEX certificate_status_previous ON app.certificate_status_history(previous_id,issue_id);
CREATE TABLE app.certificate_status (
 issue_id uuid PRIMARY KEY,
 family_id uuid NOT NULL,
 history_id uuid NOT NULL,
 status text NOT NULL,
 revision bigint NOT NULL CHECK(revision BETWEEN 1 AND 4),
 FOREIGN KEY(issue_id,family_id) REFERENCES app.certificate_issues(id,family_id),
 FOREIGN KEY(history_id,issue_id,status,revision) REFERENCES app.certificate_status_history(id,issue_id,status,revision)
);
CREATE UNIQUE INDEX certificate_one_active ON app.certificate_status(family_id) WHERE status='valid';
CREATE INDEX certificate_status_history_head ON app.certificate_status(history_id,issue_id,status);

CREATE FUNCTION app.protect_certificate_status() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF TG_OP='DELETE' THEN RAISE EXCEPTION 'immutable certificate status identity'; END IF;
 IF TG_OP='INSERT' THEN
  IF EXISTS(SELECT 1 FROM app.certificate_status WHERE issue_id=NEW.issue_id) THEN RETURN NEW; END IF;
  IF NEW.status<>'pending' OR NEW.revision<>1 THEN RAISE EXCEPTION 'invalid initial certificate status'; END IF;
  RETURN NEW;
 END IF;
 IF (NEW.issue_id,NEW.family_id) IS DISTINCT FROM (OLD.issue_id,OLD.family_id)
 OR NEW.revision<>OLD.revision+1
 OR NOT ((OLD.status='pending' AND NEW.status IN('valid','revoked')) OR (OLD.status='valid' AND NEW.status='revoked') OR (OLD.status='revoked' AND NEW.status='replaced'))
 OR NOT EXISTS(SELECT 1 FROM app.certificate_status_history WHERE id=NEW.history_id AND issue_id=OLD.issue_id AND previous_id=OLD.history_id AND revision=NEW.revision AND status=NEW.status)
 THEN RAISE EXCEPTION 'invalid certificate status transition'; END IF;
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION app.protect_certificate_status() FROM PUBLIC;
CREATE TRIGGER certificate_status_transition BEFORE INSERT OR UPDATE OR DELETE ON app.certificate_status FOR EACH ROW EXECUTE FUNCTION app.protect_certificate_status();

CREATE TABLE app.certificate_artifacts (
 issue_id uuid PRIMARY KEY REFERENCES app.certificate_issues(id),
 operation_id uuid UNIQUE NOT NULL REFERENCES app.certificate_operations(id),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 4096),
 body_hash bytea NOT NULL CHECK(octet_length(body_hash)=32),
 UNIQUE(issue_id,body_hash)
);
CREATE TABLE app.certificate_render_digests (
 issue_id uuid PRIMARY KEY REFERENCES app.certificate_issues(id),
 operation_id uuid UNIQUE NOT NULL REFERENCES app.certificate_operations(id),
 artifact bytea NOT NULL CHECK(octet_length(artifact) BETWEEN 1 AND 4096)
);

CREATE TABLE app.certificate_tasks (
 id uuid PRIMARY KEY,
 source_operation uuid NOT NULL REFERENCES app.certificate_operations(id),
 actor_id uuid NOT NULL REFERENCES app.accounts(id),
 batch_id uuid NOT NULL REFERENCES app.batches(id),
 kind text NOT NULL CHECK(kind IN('certificate_evaluate','certificate_render')),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 131072),
 body_hash bytea NOT NULL CHECK(octet_length(body_hash)=32),
 msg_id bigint UNIQUE,
 state text NOT NULL DEFAULT 'pending' CHECK(state IN('pending','running','complete','exhausted')),
 read_count integer NOT NULL DEFAULT 0 CHECK(read_count BETWEEN 0 AND 6),
 lease_until timestamptz,
 attempt_deadline timestamptz,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 admitted_at timestamptz NOT NULL,
 admission_until timestamptz NOT NULL,
 completed_at timestamptz,
 CHECK(created_at>=admitted_at AND admission_until=admitted_at+interval '30 minutes'),
 CHECK(attempt_deadline IS NULL OR attempt_deadline<=admission_until),
 CHECK((state='complete')=(completed_at IS NOT NULL))
);
CREATE INDEX certificate_tasks_operation ON app.certificate_tasks(source_operation);
CREATE INDEX certificate_tasks_actor ON app.certificate_tasks(actor_id);
CREATE INDEX certificate_tasks_batch ON app.certificate_tasks(batch_id,id);
ALTER TABLE app.certificate_operations ADD CONSTRAINT certificate_operation_task FOREIGN KEY(task_id) REFERENCES app.certificate_tasks(id);
CREATE INDEX certificate_operation_task ON app.certificate_operations(task_id);
CREATE TABLE app.certificate_notifications (
 id uuid PRIMARY KEY,
 issue_id uuid NOT NULL REFERENCES app.certificate_issues(id),
 operation_id uuid NOT NULL REFERENCES app.certificate_operations(id),
 student_id uuid NOT NULL REFERENCES app.accounts(id),
 kind text NOT NULL CHECK(kind IN('issued','revoked','replaced')),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 UNIQUE(issue_id,operation_id,kind)
);
CREATE INDEX certificate_notifications_operation ON app.certificate_notifications(operation_id);
CREATE INDEX certificate_notifications_student ON app.certificate_notifications(student_id,id);
ALTER TABLE app.identity_sessions ADD CONSTRAINT certificate_session_owner UNIQUE(id,account_id);
CREATE TABLE app.certificate_grants (
 token_hash bytea PRIMARY KEY CHECK(octet_length(token_hash)=32),
 issue_id uuid NOT NULL REFERENCES app.certificate_issues(id),
 student_id uuid NOT NULL REFERENCES app.accounts(id),
 family_id uuid NOT NULL,
 session_id uuid NOT NULL REFERENCES app.identity_sessions(id),
 authority_revision bigint NOT NULL CHECK(authority_revision>0),
 session_generation bigint NOT NULL CHECK(session_generation>0),
 purpose text NOT NULL CHECK(purpose='certificate_pdf'),
 artifact_hash bytea NOT NULL CHECK(octet_length(artifact_hash)=32),
 status_history_id uuid NOT NULL REFERENCES app.certificate_status_history(id),
 expires_at timestamptz NOT NULL,
 consumed_at timestamptz,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 CHECK(expires_at>created_at AND expires_at<=created_at+interval '60 seconds'),
 FOREIGN KEY(issue_id,family_id) REFERENCES app.certificate_issues(id,family_id),
 FOREIGN KEY(family_id,student_id) REFERENCES app.certificate_families(id,student_id),
 FOREIGN KEY(session_id,student_id) REFERENCES app.identity_sessions(id,account_id),
 FOREIGN KEY(status_history_id,issue_id) REFERENCES app.certificate_status_history(id,issue_id),
 FOREIGN KEY(issue_id,artifact_hash) REFERENCES app.certificate_artifacts(issue_id,body_hash)
);
CREATE INDEX certificate_grants_issue ON app.certificate_grants(issue_id);
CREATE INDEX certificate_grants_family ON app.certificate_grants(family_id,student_id);
CREATE INDEX certificate_grants_student ON app.certificate_grants(student_id);
CREATE INDEX certificate_grants_session ON app.certificate_grants(session_id);
CREATE INDEX certificate_grants_status ON app.certificate_grants(status_history_id);
CREATE INDEX certificate_grants_expiry ON app.certificate_grants(expires_at);

CREATE FUNCTION app.protect_certificate_operation() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF TG_OP='DELETE' OR OLD.state='confirmed' OR
 (NEW.id,NEW.kind,NEW.actor_id,NEW.batch_id,NEW.task_id,NEW.request_hash,NEW.intent,NEW.source_epoch,NEW.created_at,NEW.admitted_at,NEW.admission_until,NEW.prepared_until)
 IS DISTINCT FROM (OLD.id,OLD.kind,OLD.actor_id,OLD.batch_id,OLD.task_id,OLD.request_hash,OLD.intent,OLD.source_epoch,OLD.created_at,OLD.admitted_at,OLD.admission_until,OLD.prepared_until)
 OR NOT ((OLD.state='prepared' AND NEW.state='applied' AND NEW.result IS NOT NULL) OR
 (OLD.state='applied' AND NEW.state='confirmed' AND NEW.result=OLD.result))
 THEN RAISE EXCEPTION 'immutable certificate operation'; END IF;
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION app.protect_certificate_operation() FROM PUBLIC;
CREATE TRIGGER certificate_operation_immutable BEFORE UPDATE OR DELETE ON app.certificate_operations FOR EACH ROW EXECUTE FUNCTION app.protect_certificate_operation();

CREATE FUNCTION app.protect_certificate_task() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF TG_OP='DELETE' OR
 (NEW.id,NEW.source_operation,NEW.actor_id,NEW.batch_id,NEW.kind,NEW.body,NEW.body_hash,NEW.created_at,NEW.admitted_at,NEW.admission_until)
 IS DISTINCT FROM (OLD.id,OLD.source_operation,OLD.actor_id,OLD.batch_id,OLD.kind,OLD.body,OLD.body_hash,OLD.created_at,OLD.admitted_at,OLD.admission_until)
 OR (OLD.msg_id IS NOT NULL AND NEW.msg_id IS DISTINCT FROM OLD.msg_id)
 OR NEW.read_count<OLD.read_count OR (OLD.state='exhausted' AND NEW IS DISTINCT FROM OLD)
 OR (OLD.state='complete' AND (NEW.state<>'complete' OR NEW.completed_at IS DISTINCT FROM OLD.completed_at))
 OR (NEW.read_count=OLD.read_count AND OLD.attempt_deadline IS NOT NULL AND
 (NEW.attempt_deadline,NEW.lease_until) IS DISTINCT FROM (OLD.attempt_deadline,OLD.lease_until))
 THEN RAISE EXCEPTION 'immutable certificate task identity or deadline'; END IF;
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION app.protect_certificate_task() FROM PUBLIC;
CREATE TRIGGER certificate_task_identity BEFORE UPDATE OR DELETE ON app.certificate_tasks FOR EACH ROW EXECUTE FUNCTION app.protect_certificate_task();

CREATE FUNCTION app.exhaust_aborted_certificate_task(operation uuid) RETURNS void LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE o app.certificate_operations; original app.certificate_tasks; t app.certificate_tasks; q record; active boolean; archived boolean;
BEGIN
 SELECT * INTO o FROM app.certificate_operations WHERE id=operation;
 IF NOT FOUND OR o.state<>'confirmed' OR o.task_id IS NULL
 OR convert_from(o.result,'UTF8')::jsonb->>'error' IS DISTINCT FROM 'operation_aborted'
 OR convert_from(o.result,'UTF8')::jsonb->'receipt'->>'state' IS DISTINCT FROM 'rejected'
 OR convert_from(o.result,'UTF8')::jsonb->'receipt'->>'operation_id' IS DISTINCT FROM o.id::text
 THEN RAISE EXCEPTION 'certificate abort not confirmed'; END IF;
 SELECT * INTO original FROM app.certificate_tasks WHERE id=o.task_id;
 IF NOT FOUND OR original.msg_id IS NULL THEN RAISE EXCEPTION 'certificate abort task missing'; END IF;
 SELECT msg_id,read_ct,message INTO q FROM pgmq.q_lawyerbano_jobs WHERE msg_id=original.msg_id FOR UPDATE;
 active:=FOUND;
 IF NOT active THEN
  SELECT msg_id,read_ct,message INTO q FROM pgmq.a_lawyerbano_jobs WHERE msg_id=original.msg_id;
  IF NOT FOUND THEN RAISE EXCEPTION 'certificate abort queue evidence missing'; END IF;
 END IF;
 SELECT * INTO t FROM app.certificate_tasks WHERE id=original.id FOR UPDATE;
 IF NOT FOUND OR t.msg_id IS DISTINCT FROM original.msg_id OR t.actor_id<>o.actor_id OR t.batch_id<>o.batch_id
 OR t.state NOT IN('pending','running','exhausted')
 OR NOT ((t.kind='certificate_evaluate' AND o.kind='evaluate') OR
 (t.kind='certificate_render' AND o.kind IN('render_reserve','render')))
 OR q.message IS DISTINCT FROM jsonb_build_object('kind',t.kind,'operation_key',t.id::text)
 OR q.read_ct<t.read_count OR (NOT active AND t.state<>'exhausted')
 THEN RAISE EXCEPTION 'certificate abort queue association changed'; END IF;
 IF active THEN
  SELECT pgmq.archive('lawyerbano_jobs',q.msg_id) INTO archived;
  IF NOT archived THEN RAISE EXCEPTION 'certificate abort archive uncertain'; END IF;
 END IF;
 IF t.state<>'exhausted' THEN UPDATE app.certificate_tasks SET state='exhausted' WHERE id=t.id; END IF;
END $$;
REVOKE ALL ON FUNCTION app.exhaust_aborted_certificate_task(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.exhaust_aborted_certificate_task(uuid) TO lawyerbano_runtime;

CREATE FUNCTION app.enqueue_certificate_task(task uuid) RETURNS bigint LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE t app.certificate_tasks; queued bigint;
BEGIN
 SELECT * INTO t FROM app.certificate_tasks WHERE id=task FOR UPDATE;
 IF NOT FOUND THEN RAISE EXCEPTION 'unknown certificate task'; END IF;
 IF t.msg_id IS NOT NULL THEN RETURN t.msg_id; END IF;
 IF t.state<>'pending' OR EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held) OR
 NOT EXISTS(SELECT 1 FROM app.certificate_operations WHERE id=t.source_operation AND state='confirmed')
 THEN RAISE EXCEPTION 'certificate task held'; END IF;
 SELECT pgmq.send('lawyerbano_jobs',jsonb_build_object('kind',t.kind,'operation_key',t.id::text)) INTO queued;
 UPDATE app.certificate_tasks SET msg_id=queued WHERE id=task;
 RETURN queued;
END $$;
CREATE FUNCTION app.check_certificate_delivery(message_id bigint,delivery integer,task_kind text,operation text) RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE q record; t app.certificate_tasks;
BEGIN
 SELECT read_ct,vt,message INTO q FROM pgmq.q_lawyerbano_jobs WHERE msg_id=message_id FOR UPDATE;
 IF NOT FOUND OR q.read_ct<>delivery OR q.message->>'kind'<>task_kind OR q.message->>'operation_key'<>operation THEN RETURN false; END IF;
 SELECT * INTO t FROM app.certificate_tasks WHERE id::text=operation AND kind=task_kind AND msg_id=message_id FOR UPDATE;
 IF NOT FOUND THEN RETURN false; END IF;
 RETURN q.vt>clock_timestamp() AND t.lease_until=q.vt AND t.lease_until>clock_timestamp()
 AND t.attempt_deadline>clock_timestamp() AND t.admission_until>clock_timestamp() AND t.read_count=delivery
 AND t.state IN('running','complete') AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held)
 AND EXISTS(SELECT 1 FROM app.certificate_operations WHERE id=t.source_operation AND state='confirmed');
END $$;
CREATE FUNCTION app.claim_certificate_delivery(message_id bigint,delivery integer,task_kind text,operation text) RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE q record; t app.certificate_tasks;
BEGIN
 SELECT read_ct,vt,message INTO q FROM pgmq.q_lawyerbano_jobs WHERE msg_id=message_id FOR UPDATE;
 IF NOT FOUND OR q.read_ct<>delivery OR q.message->>'kind'<>task_kind OR q.message->>'operation_key'<>operation THEN RETURN false; END IF;
 SELECT * INTO t FROM app.certificate_tasks WHERE id::text=operation AND kind=task_kind AND msg_id=message_id FOR UPDATE;
 IF NOT FOUND OR t.state='exhausted' OR t.read_count>delivery OR delivery<1 OR delivery>5 OR q.vt<=clock_timestamp() OR t.admission_until<=clock_timestamp()
 OR EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held) OR NOT EXISTS(SELECT 1 FROM app.certificate_operations WHERE id=t.source_operation AND state='confirmed')
 THEN RETURN false; END IF;
 IF t.read_count=delivery THEN RETURN app.check_certificate_delivery(message_id,delivery,task_kind,operation); END IF;
 UPDATE app.certificate_tasks SET read_count=delivery,lease_until=q.vt,
 attempt_deadline=least(clock_timestamp()+interval '150 seconds',admission_until,q.vt),
 state=CASE WHEN state='complete' THEN state ELSE 'running' END WHERE id=t.id;
 RETURN app.check_certificate_delivery(message_id,delivery,task_kind,operation);
END $$;
CREATE FUNCTION app.complete_certificate_delivery(message_id bigint,delivery integer,task_kind text,operation text) RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
 IF NOT app.check_certificate_delivery(message_id,delivery,task_kind,operation) THEN RETURN false; END IF;
 UPDATE app.certificate_tasks SET state='complete',completed_at=coalesce(completed_at,clock_timestamp()) WHERE id::text=operation;
 RETURN app.check_certificate_delivery(message_id,delivery,task_kind,operation);
END $$;
REVOKE ALL ON FUNCTION app.enqueue_certificate_task(uuid),app.check_certificate_delivery(bigint,integer,text,text),app.claim_certificate_delivery(bigint,integer,text,text),app.complete_certificate_delivery(bigint,integer,text,text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.enqueue_certificate_task(uuid),app.check_certificate_delivery(bigint,integer,text,text),app.claim_certificate_delivery(bigint,integer,text,text),app.complete_certificate_delivery(bigint,integer,text,text) TO lawyerbano_runtime;

CREATE FUNCTION app.read_certificate_job(selected_task uuid) RETURNS TABLE(msg_id bigint,read_count integer,message jsonb) LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
 IF EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held) THEN RETURN; END IF;
 RETURN QUERY WITH chosen AS (
 SELECT q.msg_id FROM pgmq.q_lawyerbano_jobs q JOIN app.certificate_tasks t ON t.msg_id=q.msg_id
 JOIN app.certificate_operations o ON o.id=t.source_operation
 WHERE t.id=selected_task AND q.vt<=clock_timestamp() AND q.message->>'kind'=t.kind AND q.message->>'operation_key'=t.id::text
 AND o.state='confirmed' AND t.state IN('pending','running','complete')
 ORDER BY q.msg_id LIMIT 1 FOR UPDATE OF q SKIP LOCKED
 ) UPDATE pgmq.q_lawyerbano_jobs q SET read_ct=q.read_ct+1,vt=clock_timestamp()+interval '180 seconds'
 FROM chosen c WHERE q.msg_id=c.msg_id RETURNING q.msg_id,q.read_ct,q.message;
END $$;
CREATE FUNCTION app.fail_certificate_delivery(message_id bigint,delivery integer,task_kind text,operation text,terminal boolean) RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE q record; t app.certificate_tasks; archived boolean;
BEGIN
 SELECT read_ct,vt,message INTO q FROM pgmq.q_lawyerbano_jobs WHERE msg_id=message_id FOR UPDATE;
 IF NOT FOUND OR q.read_ct<>delivery OR q.vt<=clock_timestamp() OR q.message->>'kind'<>task_kind OR q.message->>'operation_key'<>operation THEN RETURN false; END IF;
 SELECT * INTO t FROM app.certificate_tasks WHERE id::text=operation AND msg_id=message_id AND kind=task_kind FOR UPDATE;
 IF NOT FOUND OR t.state='exhausted' OR t.read_count>delivery THEN RETURN false; END IF;
 IF terminal OR delivery>=5 OR t.admission_until<=clock_timestamp() THEN
  IF t.state<>'complete' THEN UPDATE app.certificate_tasks SET state='exhausted' WHERE id=t.id; END IF;
  SELECT pgmq.archive('lawyerbano_jobs',message_id) INTO archived;
  RETURN archived;
 END IF;
 RETURN true;
END $$;
CREATE FUNCTION app.archive_certificate_delivery(message_id bigint,delivery integer,task_kind text,operation text) RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE deadline timestamptz; archived boolean;
BEGIN
 IF NOT app.check_certificate_delivery(message_id,delivery,task_kind,operation) THEN RETURN false; END IF;
 SELECT least(attempt_deadline,admission_until,lease_until) INTO deadline FROM app.certificate_tasks WHERE id::text=operation AND state='complete';
 IF NOT FOUND OR deadline<=clock_timestamp() THEN RETURN false; END IF;
 SELECT pgmq.archive('lawyerbano_jobs',message_id) INTO archived;
 IF deadline<=clock_timestamp() THEN RAISE EXCEPTION 'certificate delivery expired during archive'; END IF;
 RETURN archived;
END $$;
REVOKE ALL ON FUNCTION app.archive_certificate_delivery(bigint,integer,text,text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.archive_certificate_delivery(bigint,integer,text,text) TO lawyerbano_runtime;
REVOKE ALL ON FUNCTION app.read_certificate_job(uuid),app.fail_certificate_delivery(bigint,integer,text,text,boolean) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.read_certificate_job(uuid),app.fail_certificate_delivery(bigint,integer,text,text,boolean) TO lawyerbano_runtime;

DO $$ DECLARE tab text; BEGIN
 FOREACH tab IN ARRAY ARRAY['certificate_finalizations','certificate_acceptances','certificate_issues','certificate_status_history','certificate_artifacts','certificate_render_digests','certificate_notifications'] LOOP
  EXECUTE format('CREATE TRIGGER immutable_history BEFORE UPDATE OR DELETE ON app.%I FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version()',tab);
 END LOOP;
 FOREACH tab IN ARRAY ARRAY['certificate_guard','certificate_operations','certificate_curricula','certificate_finalizations','certificate_families','certificate_acceptances','certificate_issues','certificate_status_history','certificate_status','certificate_artifacts','certificate_render_digests','certificate_tasks','certificate_notifications','certificate_grants'] LOOP
  EXECUTE format('ALTER TABLE app.%I ENABLE ROW LEVEL SECURITY',tab);
  EXECUTE format('ALTER TABLE app.%I FORCE ROW LEVEL SECURITY',tab);
  EXECUTE format('CREATE POLICY certificate_backend ON app.%I TO lawyerbano_runtime USING(true) WITH CHECK(true)',tab);
  EXECUTE format('CREATE POLICY certificate_owner ON app.%I TO lawyerbano_owner USING(true) WITH CHECK(true)',tab);
  EXECUTE format('GRANT SELECT,INSERT ON app.%I TO lawyerbano_runtime',tab);
 END LOOP;
END $$;
GRANT UPDATE ON app.certificate_guard,app.certificate_operations,app.certificate_curricula,app.certificate_families TO lawyerbano_runtime;
GRANT UPDATE(history_id,status,revision) ON app.certificate_status TO lawyerbano_runtime;
GRANT UPDATE(consumed_at) ON app.certificate_grants TO lawyerbano_runtime;
