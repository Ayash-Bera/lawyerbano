CREATE TABLE app.live_capacity_reservations (
 id uuid PRIMARY KEY,
 domain text NOT NULL CHECK(domain IN('media_ingest','attendance')),
 owner_id uuid NOT NULL,
 operation_id uuid NOT NULL UNIQUE REFERENCES app.live_operations(id),
 recovery_epoch bigint NOT NULL CHECK(recovery_epoch>0),
 operations integer NOT NULL CHECK(operations BETWEEN 1 AND 499),
 receipts integer NOT NULL CHECK(receipts=2*operations AND receipts<=998),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 4096),
 body_sha256 bytea NOT NULL CHECK(body_sha256=sha256(body)),
 UNIQUE(domain,owner_id)
);
CREATE TABLE app.live_capacity_charges (
 operation_id uuid PRIMARY KEY REFERENCES app.live_operations(id),
 reservation_id uuid NOT NULL REFERENCES app.live_capacity_reservations(id)
);
CREATE INDEX live_capacity_charge_reservation ON app.live_capacity_charges(reservation_id);

CREATE TABLE app.media_ingest_episodes (
 id uuid PRIMARY KEY,
 discovery_task_id uuid NOT NULL UNIQUE,
 admission_operation_id uuid NOT NULL UNIQUE REFERENCES app.live_operations(id),
 recovery_epoch bigint NOT NULL CHECK(recovery_epoch>0),
 admitted_at timestamptz NOT NULL,
 deadline timestamptz NOT NULL CHECK(deadline=admitted_at+interval '24 hours'),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 131072),
 body_sha256 bytea NOT NULL CHECK(body_sha256=sha256(body)),
 admission_body bytea NOT NULL CHECK(octet_length(admission_body) BETWEEN 1 AND 131072),
 admission_sha256 bytea NOT NULL CHECK(admission_sha256=sha256(admission_body))
);
CREATE TABLE app.media_ingest_work (
 task_id uuid PRIMARY KEY,
 episode_id uuid NOT NULL REFERENCES app.media_ingest_episodes(id),
 started_at timestamptz NOT NULL,
 deadline timestamptz NOT NULL CHECK(deadline=started_at+interval '15 minutes'),
 technical_failures integer NOT NULL DEFAULT 0 CHECK(technical_failures BETWEEN 0 AND 5)
);
CREATE INDEX media_ingest_work_episode ON app.media_ingest_work(episode_id);
CREATE TABLE app.media_ingest_steps (
 id uuid PRIMARY KEY,
 task_id uuid NOT NULL REFERENCES app.media_ingest_work(task_id),
 action text NOT NULL CHECK(action IN('inventory','validator','begin','part','complete','readback','abort')),
 ordinal integer NOT NULL CHECK(ordinal BETWEEN 0 AND 2048),
 generation bigint NOT NULL CHECK(generation=1),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 4194304),
 body_sha256 bytea NOT NULL CHECK(body_sha256=sha256(body)),
 state text NOT NULL DEFAULT 'pending' CHECK(state IN('pending','done','held')),
 outcome_operation_id uuid REFERENCES app.live_operations(id),
 hold_code text CHECK(hold_code IN('source_uncertain','source_conflict','source_capacity','source_unavailable','source_expired','retry_exhausted','handler_failed','invalid_contract')),
 delivery_started_at timestamptz,
 delivery_deadline timestamptz,
 UNIQUE(task_id,action,ordinal),
 CHECK((delivery_started_at IS NULL)=(delivery_deadline IS NULL)),
 CHECK(delivery_deadline=delivery_started_at+interval '120 seconds'),
 CHECK((state='pending' AND outcome_operation_id IS NULL AND hold_code IS NULL) OR
       (state='done' AND outcome_operation_id IS NOT NULL AND hold_code IS NULL) OR
       (state='held' AND hold_code IS NOT NULL))
);
CREATE INDEX media_ingest_step_outcome ON app.media_ingest_steps(outcome_operation_id);
CREATE TABLE app.media_ingest_outbox (
 step_id uuid PRIMARY KEY REFERENCES app.media_ingest_steps(id),
 operation_id uuid NOT NULL REFERENCES app.live_operations(id),
 message_id bigint UNIQUE,
 queued_at timestamptz,
 CHECK((message_id IS NULL)=(queued_at IS NULL))
);
CREATE INDEX media_ingest_outbox_operation ON app.media_ingest_outbox(operation_id);
CREATE INDEX media_ingest_outbox_pending ON app.media_ingest_outbox(step_id) WHERE message_id IS NULL;
CREATE TABLE app.media_ingest_deliveries (
 message_id bigint NOT NULL,
 read_count integer NOT NULL CHECK(read_count>0),
 step_id uuid NOT NULL REFERENCES app.media_ingest_steps(id),
 generation bigint NOT NULL CHECK(generation=1),
 recovery_epoch bigint NOT NULL CHECK(recovery_epoch>0),
 deadline timestamptz NOT NULL,
 completed_at timestamptz,
 PRIMARY KEY(message_id,read_count),
 CHECK(completed_at IS NULL OR completed_at<=deadline)
);
CREATE INDEX media_ingest_delivery_step ON app.media_ingest_deliveries(step_id);
CREATE TABLE app.media_ingest_failures (
 message_id bigint NOT NULL,
 read_count integer NOT NULL,
 step_id uuid NOT NULL REFERENCES app.media_ingest_steps(id),
 code text NOT NULL CHECK(code IN('retry_exhausted','handler_failed','invalid_contract')),
 terminal boolean NOT NULL,
 observed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(message_id,read_count)
);
CREATE INDEX media_ingest_failure_step ON app.media_ingest_failures(step_id);

CREATE TABLE app.media_ingest_selections (
 id uuid PRIMARY KEY,
 recording_id uuid NOT NULL,
 discovery_task_id uuid NOT NULL UNIQUE REFERENCES app.media_ingest_work(task_id),
 previous_id uuid UNIQUE REFERENCES app.media_ingest_selections(id),
 result_operation_id uuid NOT NULL UNIQUE REFERENCES app.live_operations(id),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 4194304),
 body_sha256 bytea NOT NULL CHECK(body_sha256=sha256(body))
);
CREATE INDEX media_ingest_selection_recording ON app.media_ingest_selections(recording_id);
CREATE UNIQUE INDEX media_ingest_selection_first ON app.media_ingest_selections(recording_id) WHERE previous_id IS NULL;

CREATE FUNCTION app.guard_media_ingest() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 CASE TG_TABLE_NAME
 WHEN 'media_ingest_work' THEN
 IF (to_jsonb(NEW)-'technical_failures')=(to_jsonb(OLD)-'technical_failures') AND NEW.technical_failures>=OLD.technical_failures THEN RETURN NEW; END IF;
 WHEN 'media_ingest_steps' THEN
 IF (to_jsonb(NEW)-ARRAY['state','outcome_operation_id','hold_code','delivery_started_at','delivery_deadline'])=(to_jsonb(OLD)-ARRAY['state','outcome_operation_id','hold_code','delivery_started_at','delivery_deadline'])
  AND (OLD.delivery_started_at IS NULL OR (NEW.delivery_started_at,NEW.delivery_deadline) IS NOT DISTINCT FROM (OLD.delivery_started_at,OLD.delivery_deadline))
  AND (OLD.state='pending' OR (NEW.state,NEW.outcome_operation_id,NEW.hold_code) IS NOT DISTINCT FROM (OLD.state,OLD.outcome_operation_id,OLD.hold_code)) THEN RETURN NEW; END IF;
 WHEN 'media_ingest_outbox' THEN
 IF NEW.step_id=OLD.step_id AND NEW.operation_id=OLD.operation_id AND (OLD.message_id IS NULL OR (NEW.message_id,NEW.queued_at) IS NOT DISTINCT FROM (OLD.message_id,OLD.queued_at)) THEN RETURN NEW; END IF;
 WHEN 'media_ingest_deliveries' THEN
 IF (to_jsonb(NEW)-'completed_at')=(to_jsonb(OLD)-'completed_at') AND (OLD.completed_at IS NULL OR NEW.completed_at=OLD.completed_at) THEN RETURN NEW; END IF;
 ELSE NULL;
 END CASE;
 RAISE EXCEPTION 'immutable source history';
END $$;

DO $$ DECLARE t text; BEGIN
 FOREACH t IN ARRAY ARRAY['live_capacity_reservations','live_capacity_charges','media_ingest_episodes','media_ingest_work','media_ingest_steps','media_ingest_outbox','media_ingest_deliveries','media_ingest_failures','media_ingest_selections'] LOOP
  EXECUTE format('ALTER TABLE app.%I ENABLE ROW LEVEL SECURITY',t);
  EXECUTE format('ALTER TABLE app.%I FORCE ROW LEVEL SECURITY',t);
  EXECUTE format('CREATE POLICY runtime ON app.%I TO lawyerbano_runtime USING(true) WITH CHECK(true)',t);
  EXECUTE format('CREATE POLICY owner_source ON app.%I TO lawyerbano_owner USING(true) WITH CHECK(true)',t);
  EXECUTE format('REVOKE ALL ON app.%I FROM PUBLIC,lawyerbano_runtime',t);
  EXECUTE format('GRANT SELECT,INSERT ON app.%I TO lawyerbano_runtime',t);
  EXECUTE format('CREATE TRIGGER immutable_source BEFORE UPDATE OR DELETE ON app.%I FOR EACH ROW EXECUTE FUNCTION app.guard_media_ingest()',t);
 END LOOP;
END $$;
GRANT UPDATE(state,outcome_operation_id,hold_code) ON app.media_ingest_steps TO lawyerbano_runtime;

SELECT pgmq.create('live_media_ingest');
REVOKE ALL ON pgmq.q_live_media_ingest,pgmq.a_live_media_ingest FROM PUBLIC,lawyerbano_runtime;

CREATE FUNCTION app.enqueue_source_step(p_step_id uuid) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE o app.media_ingest_outbox%ROWTYPE; message bigint;
BEGIN
 PERFORM app.lock_recovery_epoch();
 IF EXISTS(SELECT 1 FROM app.recovery_barrier WHERE singleton AND held) THEN RETURN NULL; END IF;
 SELECT * INTO o FROM app.media_ingest_outbox WHERE step_id=p_step_id FOR UPDATE;
 IF NOT FOUND THEN RETURN NULL; END IF;
 IF o.message_id IS NOT NULL THEN RETURN o.message_id; END IF;
 IF NOT EXISTS(SELECT 1 FROM app.live_operations WHERE live_operations.id=o.operation_id AND state='confirmed') THEN RETURN NULL; END IF;
 IF NOT EXISTS(SELECT 1 FROM app.media_ingest_steps s JOIN app.media_ingest_work w ON w.task_id=s.task_id JOIN app.media_ingest_episodes e ON e.id=w.episode_id
  WHERE s.id=p_step_id AND s.state='pending' AND w.deadline>clock_timestamp() AND e.deadline>clock_timestamp() AND e.recovery_epoch=(SELECT epoch FROM app.recovery_barrier WHERE singleton)) THEN RETURN NULL; END IF;
 SELECT pgmq.send('live_media_ingest',jsonb_build_object('kind','live_media_ingest','operation_key',p_step_id::text)) INTO message;
 UPDATE app.media_ingest_outbox SET message_id=message,queued_at=clock_timestamp() WHERE step_id=p_step_id;
 RETURN message;
END $$;

CREATE FUNCTION app.read_source_step() RETURNS TABLE(msg_id bigint,read_count integer,message jsonb)
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
 PERFORM app.lock_recovery_epoch();
 IF EXISTS(SELECT 1 FROM app.recovery_barrier WHERE singleton AND held) THEN RETURN; END IF;
 RETURN QUERY WITH selected AS (
  SELECT q.msg_id FROM pgmq.q_live_media_ingest q JOIN app.media_ingest_outbox o ON o.message_id=q.msg_id
  JOIN app.media_ingest_steps s ON s.id=o.step_id JOIN app.media_ingest_work w ON w.task_id=s.task_id
  JOIN app.media_ingest_episodes e ON e.id=w.episode_id JOIN app.live_operations op ON op.id=o.operation_id
  WHERE q.vt<=clock_timestamp() AND q.message=jsonb_build_object('kind','live_media_ingest','operation_key',s.id::text)
   AND op.state='confirmed' AND s.state='pending' AND e.recovery_epoch=(SELECT epoch FROM app.recovery_barrier WHERE singleton)
   AND e.deadline>clock_timestamp() AND w.deadline>clock_timestamp() AND w.technical_failures<5
   AND (s.delivery_deadline IS NULL OR s.delivery_deadline>clock_timestamp())
  ORDER BY q.msg_id LIMIT 1 FOR UPDATE OF q SKIP LOCKED
 ) UPDATE pgmq.q_live_media_ingest q SET read_ct=q.read_ct+1,vt=clock_timestamp()+interval '130 seconds'
 FROM selected x WHERE q.msg_id=x.msg_id RETURNING q.msg_id,q.read_ct,q.message;
END $$;

CREATE FUNCTION app.check_source_delivery(p_message_id bigint,p_read_count integer,p_step_id uuid) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE current_epoch bigint; deadline_at timestamptz;
BEGIN
 SELECT app.lock_recovery_epoch() INTO current_epoch;
 IF EXISTS(SELECT 1 FROM app.recovery_barrier WHERE singleton AND held) THEN RETURN false; END IF;
 SELECT least(q.vt,d.deadline,s.delivery_deadline,w.deadline,e.deadline) INTO deadline_at FROM pgmq.q_live_media_ingest q JOIN app.media_ingest_outbox o ON o.message_id=q.msg_id
 JOIN app.media_ingest_steps s ON s.id=o.step_id JOIN app.media_ingest_work w ON w.task_id=s.task_id JOIN app.media_ingest_episodes e ON e.id=w.episode_id
 JOIN app.media_ingest_deliveries d ON d.message_id=q.msg_id AND d.read_count=q.read_ct
 WHERE q.msg_id=p_message_id AND q.read_ct=p_read_count AND q.vt>clock_timestamp() AND s.id=p_step_id
  AND q.message=jsonb_build_object('kind','live_media_ingest','operation_key',p_step_id::text)
  AND d.step_id=s.id AND d.generation=s.generation AND d.recovery_epoch=current_epoch AND e.recovery_epoch=current_epoch
  AND d.deadline>clock_timestamp() AND s.delivery_deadline>clock_timestamp() AND w.deadline>clock_timestamp() AND e.deadline>clock_timestamp()
 FOR UPDATE OF q,s,d;
 RETURN FOUND AND deadline_at>clock_timestamp();
END $$;

CREATE FUNCTION app.claim_source_delivery(p_message_id bigint,p_read_count integer,p_step_id uuid) RETURNS timestamptz
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE current_epoch bigint; until_at timestamptz; started timestamptz;
BEGIN
 SELECT app.lock_recovery_epoch() INTO current_epoch;
 IF EXISTS(SELECT 1 FROM app.recovery_barrier WHERE singleton AND held) OR p_read_count NOT BETWEEN 1 AND 5 THEN RETURN NULL; END IF;
 SELECT least(q.vt,w.deadline,e.deadline),s.delivery_started_at INTO until_at,started
 FROM pgmq.q_live_media_ingest q JOIN app.media_ingest_outbox o ON o.message_id=q.msg_id JOIN app.live_operations op ON op.id=o.operation_id
 JOIN app.media_ingest_steps s ON s.id=o.step_id JOIN app.media_ingest_work w ON w.task_id=s.task_id JOIN app.media_ingest_episodes e ON e.id=w.episode_id
 WHERE q.msg_id=p_message_id AND q.read_ct=p_read_count AND q.vt>clock_timestamp() AND s.id=p_step_id AND s.state='pending' AND op.state='confirmed'
  AND q.message=jsonb_build_object('kind','live_media_ingest','operation_key',p_step_id::text) AND e.recovery_epoch=current_epoch AND w.technical_failures<5
 FOR UPDATE OF q,s;
 IF NOT FOUND THEN RETURN NULL; END IF;
 IF started IS NULL THEN
  started:=clock_timestamp();
  UPDATE app.media_ingest_steps SET delivery_started_at=started,delivery_deadline=started+interval '120 seconds' WHERE media_ingest_steps.id=p_step_id;
 END IF;
 until_at:=least(until_at,started+interval '120 seconds');
 IF until_at<=clock_timestamp() THEN RETURN NULL; END IF;
 INSERT INTO app.media_ingest_deliveries(message_id,read_count,step_id,generation,recovery_epoch,deadline)
 VALUES(p_message_id,p_read_count,p_step_id,1,current_epoch,until_at) ON CONFLICT DO NOTHING;
 IF NOT app.check_source_delivery(p_message_id,p_read_count,p_step_id) THEN RETURN NULL; END IF;
 RETURN (SELECT deadline FROM app.media_ingest_deliveries WHERE message_id=p_message_id AND read_count=p_read_count);
END $$;

CREATE FUNCTION app.source_outcome_confirmed(p_step_id uuid) RETURNS boolean
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 SELECT EXISTS(SELECT 1 FROM app.media_ingest_steps s
 JOIN app.live_operations op ON op.id=s.outcome_operation_id AND op.kind='media_result' AND op.resource_kind='media_task' AND op.resource_id=s.task_id AND op.state='confirmed'
 JOIN app.media_ingest_work iw ON iw.task_id=s.task_id
 JOIN app.media_ingest_episodes e ON e.id=iw.episode_id AND e.recovery_epoch=op.epoch
 JOIN app.media_work_requests w ON w.task_id=s.task_id AND w.result_operation_id=op.id
 JOIN app.media_work_results r ON r.task_id=w.task_id AND r.operation_id=op.id AND r.body=w.result_body
 JOIN app.media_ingest_selections v ON v.discovery_task_id=s.task_id AND v.result_operation_id=op.id
 WHERE s.id=p_step_id AND s.action='inventory' AND s.state='done');
$$;
REVOKE ALL ON FUNCTION app.source_outcome_confirmed(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.source_outcome_confirmed(uuid) TO lawyerbano_runtime;

CREATE FUNCTION app.complete_source_delivery(p_message_id bigint,p_read_count integer,p_step_id uuid) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
 IF NOT app.check_source_delivery(p_message_id,p_read_count,p_step_id) THEN RETURN false; END IF;
 IF NOT app.source_outcome_confirmed(p_step_id) THEN RETURN false; END IF;
 UPDATE app.media_ingest_deliveries SET completed_at=coalesce(completed_at,clock_timestamp()) WHERE message_id=p_message_id AND read_count=p_read_count;
 RETURN FOUND;
END $$;

CREATE FUNCTION app.archive_source_delivery(p_message_id bigint,p_read_count integer,p_step_id uuid) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE current_epoch bigint; until_at timestamptz;
BEGIN
 IF app.check_source_delivery(p_message_id,p_read_count,p_step_id) THEN
  IF NOT EXISTS(SELECT 1 FROM app.media_ingest_deliveries WHERE message_id=p_message_id AND read_count=p_read_count AND completed_at IS NOT NULL) OR NOT app.source_outcome_confirmed(p_step_id) THEN RETURN false; END IF;
  RETURN pgmq.archive('live_media_ingest',p_message_id);
 END IF;
 SELECT app.lock_recovery_epoch() INTO current_epoch;
 IF EXISTS(SELECT 1 FROM app.recovery_barrier WHERE singleton AND held) THEN RETURN false; END IF;
 SELECT least(a.vt,d.deadline,s.delivery_deadline,w.deadline,e.deadline) INTO until_at
 FROM pgmq.a_live_media_ingest a JOIN app.media_ingest_outbox o ON o.message_id=a.msg_id
 JOIN app.media_ingest_steps s ON s.id=o.step_id JOIN app.media_ingest_work w ON w.task_id=s.task_id
 JOIN app.media_ingest_episodes e ON e.id=w.episode_id
 JOIN app.media_ingest_deliveries d ON d.message_id=a.msg_id AND d.read_count=a.read_ct
 WHERE a.msg_id=p_message_id AND a.read_ct=p_read_count AND s.id=p_step_id
  AND a.message=jsonb_build_object('kind','live_media_ingest','operation_key',p_step_id::text)
  AND d.step_id=s.id AND d.generation=s.generation AND d.recovery_epoch=current_epoch AND e.recovery_epoch=current_epoch
  AND d.completed_at IS NOT NULL AND NOT EXISTS(SELECT 1 FROM pgmq.q_live_media_ingest q WHERE q.msg_id=a.msg_id)
 FOR UPDATE OF s,d;
 RETURN FOUND AND until_at>clock_timestamp() AND app.source_outcome_confirmed(p_step_id);
END $$;

CREATE FUNCTION app.fail_source_delivery(p_message_id bigint,p_read_count integer,p_step_id uuid,reason text,is_terminal boolean) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE task uuid;
BEGIN
 IF reason NOT IN('handler_failed','retry_exhausted','invalid_contract') OR NOT app.check_source_delivery(p_message_id,p_read_count,p_step_id) THEN RETURN false; END IF;
 SELECT s.task_id INTO task FROM pgmq.q_live_media_ingest q JOIN app.media_ingest_outbox o ON o.message_id=q.msg_id JOIN app.media_ingest_steps s ON s.id=o.step_id
 WHERE q.msg_id=p_message_id AND q.read_ct=p_read_count AND q.vt>clock_timestamp() AND s.id=p_step_id AND s.state='pending'
  AND q.message=jsonb_build_object('kind','live_media_ingest','operation_key',p_step_id::text) FOR UPDATE OF q,s;
 IF NOT FOUND THEN RETURN false; END IF;
 INSERT INTO app.media_ingest_failures(message_id,read_count,step_id,code,terminal) VALUES(p_message_id,p_read_count,p_step_id,reason,is_terminal) ON CONFLICT DO NOTHING;
 IF NOT FOUND THEN RETURN true; END IF;
 UPDATE app.media_ingest_work SET technical_failures=least(5,technical_failures+1) WHERE task_id=task;
 IF is_terminal OR EXISTS(SELECT 1 FROM app.media_ingest_work WHERE task_id=task AND technical_failures>=5) THEN
  UPDATE app.media_ingest_steps SET state='held',hold_code=reason WHERE media_ingest_steps.id=p_step_id;
 ELSE
  UPDATE pgmq.q_live_media_ingest SET vt=clock_timestamp() WHERE msg_id=p_message_id;
 END IF;
 RETURN true;
END $$;

REVOKE ALL ON FUNCTION app.guard_media_ingest(),app.enqueue_source_step(uuid),app.read_source_step(),app.check_source_delivery(bigint,integer,uuid),app.claim_source_delivery(bigint,integer,uuid),app.complete_source_delivery(bigint,integer,uuid),app.archive_source_delivery(bigint,integer,uuid),app.fail_source_delivery(bigint,integer,uuid,text,boolean) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.enqueue_source_step(uuid),app.read_source_step(),app.check_source_delivery(bigint,integer,uuid),app.claim_source_delivery(bigint,integer,uuid),app.complete_source_delivery(bigint,integer,uuid),app.archive_source_delivery(bigint,integer,uuid),app.fail_source_delivery(bigint,integer,uuid,text,boolean) TO lawyerbano_runtime;
