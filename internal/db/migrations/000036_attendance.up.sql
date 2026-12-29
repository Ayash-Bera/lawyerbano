CREATE TABLE app.attendance_command_candidates (
 id uuid PRIMARY KEY, kind text NOT NULL CHECK(kind IN('attendance_episode','attendance_publish','attendance_correction','attendance_restart')),
 request_sha256 text NOT NULL CHECK(request_sha256 ~ '^[0-9a-f]{64}$'),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 16777216),
 body_sha256 text NOT NULL CHECK(body_sha256=encode(sha256(body),'hex'))
);

CREATE TABLE app.attendance_episodes (
 id uuid PRIMARY KEY, class_id uuid NOT NULL REFERENCES app.classes(id), batch_id uuid NOT NULL REFERENCES app.batches(id),
 class_revision bigint NOT NULL CHECK(class_revision BETWEEN 1 AND 9007199254740991),
 operation_id uuid NOT NULL UNIQUE REFERENCES app.live_operations(id),
 inventory_sha256 text NOT NULL CHECK(inventory_sha256 ~ '^[0-9a-f]{64}$'),
 started_at timestamptz NOT NULL, deadline timestamptz NOT NULL CHECK(deadline=started_at+interval '24 hours'),
 predecessor_id uuid REFERENCES app.attendance_episodes(id), reason text NOT NULL CHECK(length(reason) BETWEEN 1 AND 1000),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 65536),
 body_sha256 text NOT NULL CHECK(body_sha256=encode(sha256(body),'hex')),
 UNIQUE(id,class_id,batch_id,class_revision), UNIQUE(class_id,class_revision,inventory_sha256),
 FOREIGN KEY(class_id,class_revision) REFERENCES app.class_revisions(class_id,revision)
);
CREATE INDEX attendance_episode_batch ON app.attendance_episodes(batch_id,class_id);
CREATE INDEX attendance_episode_predecessor ON app.attendance_episodes(predecessor_id);

CREATE TABLE app.attendance_scans (
 id uuid PRIMARY KEY, episode_id uuid NOT NULL REFERENCES app.attendance_episodes(id), generation smallint NOT NULL CHECK(generation BETWEEN 1 AND 2),
 predecessor_id uuid REFERENCES app.attendance_scans(id), started_at timestamptz NOT NULL,
 deadline timestamptz NOT NULL CHECK(deadline=started_at+interval '10 minutes'),
 operation_id uuid NOT NULL REFERENCES app.live_operations(id),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 65536),
 body_sha256 text NOT NULL CHECK(body_sha256=encode(sha256(body),'hex')),
 UNIQUE(episode_id,generation), UNIQUE(id,episode_id), CHECK((generation=1)=(predecessor_id IS NULL))
);
CREATE INDEX attendance_scan_predecessor ON app.attendance_scans(predecessor_id);
CREATE INDEX attendance_scan_operation ON app.attendance_scans(operation_id);

CREATE TABLE app.attendance_tasks (
 id uuid PRIMARY KEY, episode_id uuid NOT NULL, scan_id uuid NOT NULL,
 ordinal smallint NOT NULL CHECK(ordinal BETWEEN 1 AND 50),
 predecessor_sha256 text NOT NULL CHECK(predecessor_sha256='' OR predecessor_sha256 ~ '^[0-9a-f]{64}$'),
 cursor_sha256 text NOT NULL CHECK(cursor_sha256 ~ '^[0-9a-f]{64}$'), cursor_ciphertext bytea,
 operation_id uuid NOT NULL REFERENCES app.live_operations(id),
 UNIQUE(scan_id,ordinal), UNIQUE(id,scan_id,ordinal),
 FOREIGN KEY(scan_id,episode_id) REFERENCES app.attendance_scans(id,episode_id),
 CHECK(ordinal<>1 OR predecessor_sha256=''),
 CHECK(cursor_ciphertext IS NULL OR octet_length(cursor_ciphertext) BETWEEN 29 AND 8192)
);
CREATE INDEX attendance_task_episode ON app.attendance_tasks(episode_id);
CREATE INDEX attendance_task_operation ON app.attendance_tasks(operation_id);

CREATE TABLE app.attendance_page_candidates (
 task_id uuid PRIMARY KEY, scan_id uuid NOT NULL, ordinal smallint NOT NULL,
 raw_ciphertext bytea NOT NULL CHECK(octet_length(raw_ciphertext) BETWEEN 29 AND 1048604),
 cipher_sha256 text NOT NULL CHECK(cipher_sha256=encode(sha256(raw_ciphertext),'hex')),
 raw_sha256 text NOT NULL CHECK(raw_sha256 ~ '^[0-9a-f]{64}$'), raw_length integer NOT NULL CHECK(raw_length BETWEEN 1 AND 1048576),
 raw_rows integer NOT NULL CHECK(raw_rows BETWEEN 0 AND 100),
 requested_at timestamptz NOT NULL, received_at timestamptz NOT NULL CHECK(received_at>=requested_at),
 FOREIGN KEY(task_id,scan_id,ordinal) REFERENCES app.attendance_tasks(id,scan_id,ordinal),
 UNIQUE(scan_id,ordinal), UNIQUE(task_id,raw_sha256)
);

CREATE TABLE app.attendance_pages (
 task_id uuid PRIMARY KEY, scan_id uuid NOT NULL, ordinal smallint NOT NULL,
 operation_id uuid NOT NULL UNIQUE REFERENCES app.live_operations(id),
 raw_sha256 text NOT NULL, raw_length integer NOT NULL CHECK(raw_length BETWEEN 1 AND 1048576),
 raw_rows integer NOT NULL CHECK(raw_rows BETWEEN 0 AND 100),
 predecessor_sha256 text NOT NULL, cursor_sha256 text NOT NULL,
 next_cursor_sha256 text NOT NULL CHECK(next_cursor_sha256 ~ '^[0-9a-f]{64}$'), terminal boolean NOT NULL,
 total_records integer CHECK(total_records BETWEEN 0 AND 5000), page_count integer CHECK(page_count BETWEEN 0 AND 50),
 FOREIGN KEY(task_id,scan_id,ordinal) REFERENCES app.attendance_tasks(id,scan_id,ordinal),
 FOREIGN KEY(task_id,raw_sha256) REFERENCES app.attendance_page_candidates(task_id,raw_sha256), UNIQUE(scan_id,ordinal)
);

CREATE TABLE app.attendance_seals (
 scan_id uuid PRIMARY KEY REFERENCES app.attendance_scans(id), operation_id uuid NOT NULL UNIQUE REFERENCES app.live_operations(id),
 page_count smallint NOT NULL CHECK(page_count BETWEEN 1 AND 50), raw_rows integer NOT NULL CHECK(raw_rows BETWEEN 0 AND 5000),
 raw_bytes integer NOT NULL CHECK(raw_bytes BETWEEN 1 AND 16777216),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 65536), body_sha256 text NOT NULL CHECK(body_sha256=encode(sha256(body),'hex'))
);

CREATE TABLE app.attendance_manifests (
 id uuid PRIMARY KEY, batch_id uuid NOT NULL REFERENCES app.batches(id), class_id uuid NOT NULL REFERENCES app.classes(id),
 logical_class_id uuid NOT NULL REFERENCES app.classes(id), class_revision bigint NOT NULL CHECK(class_revision BETWEEN 1 AND 9007199254740991),
 scan_id uuid REFERENCES app.attendance_seals(scan_id), operation_id uuid NOT NULL REFERENCES app.live_operations(id),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 16777216), body_sha256 text NOT NULL CHECK(body_sha256=encode(sha256(body),'hex')),
 UNIQUE(class_id,body_sha256), UNIQUE(id,batch_id,class_id,logical_class_id,class_revision),
 FOREIGN KEY(class_id,class_revision) REFERENCES app.class_revisions(class_id,revision)
);
CREATE INDEX attendance_manifest_batch ON app.attendance_manifests(batch_id,logical_class_id);
CREATE INDEX attendance_manifest_scan ON app.attendance_manifests(scan_id);
CREATE INDEX attendance_manifest_operation ON app.attendance_manifests(operation_id);

CREATE TABLE app.attendance_publications (
 operation_id uuid PRIMARY KEY REFERENCES app.live_operations(id), manifest_id uuid NOT NULL REFERENCES app.attendance_manifests(id),
 logical_class_id uuid NOT NULL REFERENCES app.classes(id), revision bigint NOT NULL CHECK(revision BETWEEN 1 AND 9007199254740991),
 evaluation_count integer NOT NULL CHECK(evaluation_count>=0), evaluation_root text NOT NULL CHECK(evaluation_root ~ '^[0-9a-f]{64}$'),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 65536), body_sha256 text NOT NULL CHECK(body_sha256=encode(sha256(body),'hex')),
 UNIQUE(logical_class_id,revision)
);
CREATE INDEX attendance_publication_manifest ON app.attendance_publications(manifest_id);

ALTER TABLE app.purchase_enrollments ADD CONSTRAINT attendance_enrollment_origin UNIQUE(order_id,student_id,batch_id);

CREATE TABLE app.attendance_evaluations (
 id uuid PRIMARY KEY, batch_id uuid NOT NULL, class_id uuid NOT NULL, logical_class_id uuid NOT NULL, class_revision bigint NOT NULL,
 enrollment_id uuid NOT NULL REFERENCES app.checkout_orders(id), student_id uuid NOT NULL REFERENCES app.accounts(id),
 manifest_id uuid NOT NULL, operation_id uuid NOT NULL REFERENCES app.live_operations(id),
 revision bigint NOT NULL CHECK(revision BETWEEN 1 AND 9007199254740991), parent_id uuid,
 status text NOT NULL CHECK(status IN ('present','absent','pending_review','excluded')), final boolean NOT NULL,
 attended_ms bigint NOT NULL CHECK(attended_ms>=0), teaching_ms bigint NOT NULL CHECK(teaching_ms>=attended_ms), required_ms bigint NOT NULL CHECK(required_ms>=0),
 review_revision bigint NOT NULL CHECK(review_revision>=0), correction_revision bigint NOT NULL CHECK(correction_revision>=0),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 65536), body_sha256 text NOT NULL CHECK(body_sha256=encode(sha256(body),'hex')),
 FOREIGN KEY(manifest_id,batch_id,class_id,logical_class_id,class_revision) REFERENCES app.attendance_manifests(id,batch_id,class_id,logical_class_id,class_revision),
 FOREIGN KEY(enrollment_id,student_id,batch_id) REFERENCES app.purchase_enrollments(order_id,student_id,batch_id),
 UNIQUE(id,batch_id,logical_class_id,enrollment_id,student_id), UNIQUE(logical_class_id,enrollment_id,revision),
 UNIQUE(logical_class_id,enrollment_id,manifest_id,correction_revision),
 FOREIGN KEY(parent_id,batch_id,logical_class_id,enrollment_id,student_id) REFERENCES app.attendance_evaluations(id,batch_id,logical_class_id,enrollment_id,student_id),
 CHECK((revision=1)=(parent_id IS NULL)), CHECK(final=(status<>'pending_review')),
 CHECK(status NOT IN('present','absent') OR teaching_ms>0),
 CHECK(required_ms=(teaching_ms/100)*45+((teaching_ms%100)*45+99)/100),
 CHECK(status<>'present' OR attended_ms>=required_ms), CHECK(status<>'absent' OR attended_ms<required_ms)
);
CREATE INDEX attendance_evaluation_student ON app.attendance_evaluations(student_id,batch_id,id);
CREATE INDEX attendance_evaluation_class ON app.attendance_evaluations(class_id,id);
CREATE INDEX attendance_evaluation_manifest ON app.attendance_evaluations(manifest_id);
CREATE INDEX attendance_evaluation_operation ON app.attendance_evaluations(operation_id);
CREATE INDEX attendance_evaluation_parent ON app.attendance_evaluations(parent_id);

CREATE TABLE app.attendance_class_heads (
 logical_class_id uuid PRIMARY KEY REFERENCES app.classes(id), batch_id uuid NOT NULL REFERENCES app.batches(id),
 class_id uuid NOT NULL REFERENCES app.classes(id), class_revision bigint NOT NULL,
 manifest_id uuid NOT NULL, operation_id uuid NOT NULL REFERENCES app.live_operations(id),
 publication_revision bigint NOT NULL CHECK(publication_revision>0),
 disposition text NOT NULL CHECK(disposition IN('held','canceled','pending_review')),
 review_revision bigint NOT NULL DEFAULT 0 CHECK(review_revision>=0),
 FOREIGN KEY(manifest_id,batch_id,class_id,logical_class_id,class_revision) REFERENCES app.attendance_manifests(id,batch_id,class_id,logical_class_id,class_revision)
);
CREATE INDEX attendance_class_head_batch ON app.attendance_class_heads(batch_id,logical_class_id);
CREATE INDEX attendance_class_head_operation ON app.attendance_class_heads(operation_id);

CREATE TABLE app.attendance_heads (
 batch_id uuid NOT NULL, logical_class_id uuid NOT NULL, enrollment_id uuid NOT NULL, student_id uuid NOT NULL,
 evaluation_id uuid NOT NULL, revision bigint NOT NULL CHECK(revision>0),
 review_revision bigint NOT NULL DEFAULT 0 CHECK(review_revision>=0), pending_review boolean NOT NULL,
 PRIMARY KEY(logical_class_id,enrollment_id),
 FOREIGN KEY(evaluation_id,batch_id,logical_class_id,enrollment_id,student_id) REFERENCES app.attendance_evaluations(id,batch_id,logical_class_id,enrollment_id,student_id)
);
CREATE INDEX attendance_head_student ON app.attendance_heads(student_id,batch_id,logical_class_id);
CREATE INDEX attendance_head_evaluation ON app.attendance_heads(evaluation_id);

CREATE TABLE app.attendance_reviews (
 id uuid PRIMARY KEY, batch_id uuid NOT NULL, logical_class_id uuid NOT NULL, enrollment_id uuid NOT NULL, student_id uuid NOT NULL,
 evaluation_id uuid NOT NULL, revision bigint NOT NULL CHECK(revision>0),
 actor_id uuid NOT NULL REFERENCES app.accounts(id), operation_id uuid NOT NULL UNIQUE REFERENCES app.live_operations(id),
 kind text NOT NULL CHECK(kind IN('request','correction','late_evidence')),
 reason text NOT NULL CHECK(length(btrim(reason)) BETWEEN 1 AND 1000), source_ref text NOT NULL CHECK(length(source_ref)<=500 AND (kind='request' OR length(btrim(source_ref))>0)),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 65536), body_sha256 text NOT NULL CHECK(body_sha256=encode(sha256(body),'hex')),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(), UNIQUE(logical_class_id,enrollment_id,revision),
 FOREIGN KEY(evaluation_id,batch_id,logical_class_id,enrollment_id,student_id) REFERENCES app.attendance_evaluations(id,batch_id,logical_class_id,enrollment_id,student_id)
);
CREATE INDEX attendance_review_evaluation ON app.attendance_reviews(evaluation_id);
CREATE INDEX attendance_review_actor ON app.attendance_reviews(actor_id);
CREATE INDEX attendance_review_student ON app.attendance_reviews(student_id,batch_id,id);

CREATE TABLE app.attendance_outbox (
 id uuid PRIMARY KEY, evaluation_id uuid NOT NULL REFERENCES app.attendance_evaluations(id),
 operation_id uuid NOT NULL REFERENCES app.live_operations(id),
 kind text NOT NULL CHECK(kind='attendance.final-change'),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 65536), body_sha256 text NOT NULL CHECK(body_sha256=encode(sha256(body),'hex')),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(), UNIQUE(evaluation_id,kind)
);
CREATE INDEX attendance_outbox_operation ON app.attendance_outbox(operation_id);

CREATE TABLE app.attendance_task_state (
 task_id uuid PRIMARY KEY REFERENCES app.attendance_tasks(id), message_id bigint UNIQUE,
 read_count integer NOT NULL DEFAULT 0 CHECK(read_count BETWEEN 0 AND 5), lease_until timestamptz,
 state text NOT NULL DEFAULT 'pending' CHECK(state IN('pending','working','complete','held')),
 reason text NOT NULL DEFAULT '' CHECK(length(reason)<=100), completed_at timestamptz
);

DO $$ DECLARE tab text; BEGIN
 FOREACH tab IN ARRAY ARRAY['attendance_command_candidates','attendance_episodes','attendance_scans','attendance_tasks','attendance_page_candidates','attendance_pages','attendance_seals','attendance_manifests','attendance_publications','attendance_evaluations','attendance_class_heads','attendance_heads','attendance_reviews','attendance_outbox','attendance_task_state'] LOOP
  EXECUTE format('ALTER TABLE app.%I ENABLE ROW LEVEL SECURITY',tab);
  EXECUTE format('ALTER TABLE app.%I FORCE ROW LEVEL SECURITY',tab);
  EXECUTE format('REVOKE ALL ON app.%I FROM PUBLIC',tab);
  EXECUTE format('CREATE POLICY attendance_runtime ON app.%I TO lawyerbano_runtime USING(true) WITH CHECK(true)',tab);
  EXECUTE format('CREATE POLICY attendance_owner ON app.%I TO lawyerbano_owner USING(true) WITH CHECK(true)',tab);
  EXECUTE format('GRANT SELECT,INSERT ON app.%I TO lawyerbano_runtime',tab);
  IF tab NOT IN('attendance_class_heads','attendance_heads','attendance_task_state') THEN
   EXECUTE format('CREATE TRIGGER attendance_immutable BEFORE UPDATE OR DELETE ON app.%I FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version()',tab);
  END IF;
  IF tab NOT IN('attendance_task_state','attendance_page_candidates','attendance_command_candidates') THEN
   EXECUTE format('CREATE TRIGGER attendance_revision AFTER INSERT OR UPDATE ON app.%I FOR EACH ROW EXECUTE FUNCTION app.bump_live_revision()',tab);
  END IF;
 END LOOP;
END $$;
GRANT UPDATE(class_id,class_revision,manifest_id,operation_id,publication_revision,disposition,review_revision) ON app.attendance_class_heads TO lawyerbano_runtime;
GRANT UPDATE(evaluation_id,revision,review_revision,pending_review) ON app.attendance_heads TO lawyerbano_runtime;

SELECT pgmq.create('attendance_reports');
ALTER TABLE pgmq.q_attendance_reports ADD COLUMN IF NOT EXISTS last_read_at timestamptz;
REVOKE ALL ON pgmq.q_attendance_reports,pgmq.a_attendance_reports FROM PUBLIC,lawyerbano_runtime;

CREATE FUNCTION app.read_attendance_job() RETURNS TABLE(msg_id bigint,read_count integer,message jsonb)
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE retired record;
BEGIN
 IF EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held) THEN RETURN; END IF;
 FOR retired IN
  SELECT q.msg_id,s.task_id,
   CASE WHEN e.deadline<=clock_timestamp() THEN 'episode_expired'
    WHEN scan.deadline<=clock_timestamp() THEN 'scan_expired'
    WHEN q.read_ct>=5 THEN 'delivery_limit' ELSE 'scan_superseded' END AS why
  FROM pgmq.q_attendance_reports q
  JOIN app.attendance_task_state s ON s.message_id=q.msg_id
  JOIN app.attendance_tasks t ON t.id=s.task_id
  JOIN app.attendance_scans scan ON scan.id=t.scan_id JOIN app.attendance_episodes e ON e.id=t.episode_id
  WHERE q.vt<=clock_timestamp() AND s.state IN('pending','working')
  AND (q.read_ct>=5 OR scan.deadline<=clock_timestamp() OR e.deadline<=clock_timestamp()
   OR EXISTS(SELECT 1 FROM app.attendance_scans newer WHERE newer.episode_id=e.id AND newer.generation>scan.generation))
  ORDER BY q.msg_id LIMIT 100 FOR UPDATE OF q SKIP LOCKED
 LOOP
  UPDATE app.attendance_task_state SET state='held',reason=retired.why WHERE task_id=retired.task_id;
  PERFORM pgmq.archive('attendance_reports',retired.msg_id);
 END LOOP;
 RETURN QUERY
 WITH available AS (
  SELECT q.msg_id FROM pgmq.q_attendance_reports q
  JOIN app.attendance_task_state s ON s.message_id=q.msg_id AND s.task_id::text=q.message->>'operation_key'
  JOIN app.attendance_tasks t ON t.id=s.task_id
  JOIN app.attendance_scans scan ON scan.id=t.scan_id JOIN app.attendance_episodes e ON e.id=t.episode_id
  WHERE q.vt<=clock_timestamp() AND s.state IN('pending','working') AND q.read_ct<5
  AND scan.deadline>clock_timestamp() AND e.deadline>clock_timestamp()
  AND NOT EXISTS(SELECT 1 FROM app.attendance_scans newer WHERE newer.episode_id=e.id AND newer.generation>scan.generation)
  AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held)
  ORDER BY q.msg_id LIMIT 1 FOR UPDATE OF q SKIP LOCKED
 ), selected AS (
  UPDATE pgmq.q_attendance_reports q SET vt=clock_timestamp()+interval '75 seconds',read_ct=read_ct+1,last_read_at=clock_timestamp()
  FROM available a WHERE q.msg_id=a.msg_id RETURNING q.msg_id,q.read_ct,q.message
 ) SELECT * FROM selected;
END
$$;

CREATE FUNCTION app.claim_attendance_delivery(id bigint,delivery integer,target uuid) RETURNS timestamptz
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE until_at timestamptz; actual integer; body jsonb;
BEGIN
 SELECT vt,read_ct,message INTO until_at,actual,body FROM pgmq.q_attendance_reports WHERE msg_id=id FOR UPDATE;
 IF NOT FOUND THEN RETURN NULL; END IF;
 PERFORM 1 FROM app.attendance_task_state WHERE task_id=target AND message_id=id
 AND state IN('pending','working') AND read_count<=delivery FOR UPDATE;
 IF NOT FOUND OR delivery IS NULL OR delivery<1 OR delivery>5 OR actual<>delivery OR until_at<=clock_timestamp()
  OR body<>jsonb_build_object('kind','attendance_page','operation_key',target::text)
  OR EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held) THEN RETURN NULL; END IF;
 UPDATE app.attendance_task_state SET state='working',read_count=delivery,lease_until=until_at
 WHERE task_id=target AND message_id=id AND state IN('pending','working') AND read_count<=delivery;
 IF NOT FOUND THEN RETURN NULL; END IF;
 IF until_at<=clock_timestamp() OR EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held) THEN
  RAISE EXCEPTION 'attendance delivery expired after claim' USING ERRCODE='P0036';
 END IF;
 RETURN until_at;
EXCEPTION WHEN SQLSTATE 'P0036' THEN RETURN NULL;
END $$;

CREATE FUNCTION app.check_attendance_delivery(id bigint,delivery integer,target uuid) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE queued pgmq.q_attendance_reports%ROWTYPE; claimed app.attendance_task_state%ROWTYPE;
BEGIN
 SELECT * INTO queued FROM pgmq.q_attendance_reports WHERE msg_id=id FOR UPDATE;
 IF NOT FOUND THEN RETURN false; END IF;
 SELECT * INTO claimed FROM app.attendance_task_state WHERE task_id=target FOR UPDATE;
 IF NOT FOUND THEN RETURN false; END IF;
 RETURN delivery IS NOT NULL AND delivery BETWEEN 1 AND 5 AND queued.read_ct=delivery
 AND claimed.message_id=id AND claimed.read_count=delivery AND claimed.state='working'
 AND queued.vt>clock_timestamp() AND claimed.lease_until=queued.vt
 AND queued.message=jsonb_build_object('kind','attendance_page','operation_key',target::text)
 AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held);
END $$;

CREATE FUNCTION app.attendance_delivery_deadline(id bigint,delivery integer,target uuid) RETURNS timestamptz
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 SELECT least(q.last_read_at+interval '60 seconds',scan.deadline,episode.deadline)
 FROM pgmq.q_attendance_reports q JOIN app.attendance_task_state s ON s.message_id=q.msg_id
 JOIN app.attendance_tasks t ON t.id=s.task_id JOIN app.attendance_scans scan ON scan.id=t.scan_id
 JOIN app.attendance_episodes episode ON episode.id=t.episode_id
 WHERE q.msg_id=$1 AND q.read_ct=$2 AND $2 BETWEEN 1 AND 5 AND t.id=$3
 AND q.last_read_at IS NOT NULL
 AND q.vt>clock_timestamp() AND s.state IN('pending','working')
 AND q.message=jsonb_build_object('kind','attendance_page','operation_key',$3::text)
 AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held);
$$;

CREATE FUNCTION app.enqueue_attendance_task(target uuid) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE queued bigint;
BEGIN
 PERFORM pg_advisory_xact_lock(hashtextextended('attendance-task:'||target::text,736036));
 SELECT message_id INTO queued FROM app.attendance_task_state WHERE task_id=target;
 IF queued IS NOT NULL THEN RETURN queued; END IF;
 IF NOT EXISTS(SELECT 1 FROM app.attendance_tasks t JOIN app.live_operations o ON o.id=t.operation_id AND o.state='confirmed'
 WHERE t.id=target) OR EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held) THEN RAISE EXCEPTION 'attendance task unavailable'; END IF;
 SELECT pgmq.send('attendance_reports',jsonb_build_object('kind','attendance_page','operation_key',target::text)) INTO queued;
 INSERT INTO app.attendance_task_state(task_id,message_id) VALUES(target,queued);
 RETURN queued;
END $$;

CREATE FUNCTION app.finish_attendance_delivery(id bigint,delivery integer,target uuid,terminal boolean,why text) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE original_lease timestamptz;
BEGIN
 IF terminal IS NULL OR why IS NULL OR length(why)>100 OR delivery IS NULL OR delivery NOT BETWEEN 1 AND 5
  OR EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held) THEN RETURN false; END IF;
 IF NOT app.check_attendance_delivery(id,delivery,target) THEN
  RETURN EXISTS(SELECT 1 FROM pgmq.a_attendance_reports a JOIN app.attendance_task_state s ON s.message_id=a.msg_id
   WHERE a.msg_id=id AND a.read_ct=delivery AND s.task_id=target AND s.read_count=delivery
   AND a.message=jsonb_build_object('kind','attendance_page','operation_key',target::text)
   AND ((why='' AND s.state='complete') OR (why<>'' AND terminal AND s.state='held' AND s.reason=why)));
 END IF;
 IF why='' AND NOT EXISTS(SELECT 1 FROM app.attendance_pages p JOIN app.live_operations o ON o.id=p.operation_id AND o.state='confirmed' WHERE p.task_id=target) THEN RETURN false; END IF;
 IF NOT app.check_attendance_delivery(id,delivery,target) THEN RETURN false; END IF;
 SELECT lease_until INTO original_lease FROM app.attendance_task_state WHERE task_id=target;
 UPDATE app.attendance_task_state SET state=CASE WHEN why='' THEN 'complete' WHEN terminal THEN 'held' ELSE 'pending' END,
 reason=why,completed_at=CASE WHEN why='' THEN clock_timestamp() END WHERE task_id=target;
 IF why='' OR terminal THEN PERFORM pgmq.archive('attendance_reports',id); END IF;
 IF original_lease IS NULL OR original_lease<=clock_timestamp() OR EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held) THEN
  RAISE EXCEPTION 'attendance delivery expired after acknowledgement' USING ERRCODE='P0036';
 END IF;
 RETURN true;
EXCEPTION WHEN SQLSTATE 'P0036' THEN RETURN false;
END $$;
REVOKE ALL ON FUNCTION app.read_attendance_job(),app.claim_attendance_delivery(bigint,integer,uuid),app.check_attendance_delivery(bigint,integer,uuid),app.attendance_delivery_deadline(bigint,integer,uuid),app.enqueue_attendance_task(uuid),app.finish_attendance_delivery(bigint,integer,uuid,boolean,text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.read_attendance_job(),app.claim_attendance_delivery(bigint,integer,uuid),app.check_attendance_delivery(bigint,integer,uuid),app.attendance_delivery_deadline(bigint,integer,uuid),app.enqueue_attendance_task(uuid),app.finish_attendance_delivery(bigint,integer,uuid,boolean,text) TO lawyerbano_runtime;
