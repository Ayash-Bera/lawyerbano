CREATE TABLE app.notification_sources (
 id uuid PRIMARY KEY, kind text NOT NULL CHECK(kind IN ('purchase_effect','announcement_publication')),
 event_id uuid NOT NULL, purchase_effect_id uuid REFERENCES app.purchase_outbox(id), publication_event_id uuid REFERENCES app.announcement_publications(event_id),
 operation_id uuid REFERENCES app.financial_operations(id), revision bigint NOT NULL CHECK(revision>0),
 binding_hash bytea NOT NULL CHECK(octet_length(binding_hash)=32), category text NOT NULL CHECK(category IN ('operational','promotional','unclassified')),
 resource_id uuid NOT NULL, source_at timestamptz NOT NULL, created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 UNIQUE(kind,event_id),
 CHECK((kind='purchase_effect' AND purchase_effect_id IS NOT NULL AND purchase_effect_id=event_id AND publication_event_id IS NULL AND operation_id IS NOT NULL AND category='operational') OR
 (kind='announcement_publication' AND publication_event_id IS NOT NULL AND publication_event_id=event_id AND purchase_effect_id IS NULL AND operation_id IS NULL))
);
CREATE INDEX notification_source_purchase ON app.notification_sources(purchase_effect_id);
CREATE INDEX notification_source_publication ON app.notification_sources(publication_event_id);
CREATE INDEX notification_source_operation ON app.notification_sources(operation_id);
CREATE TABLE app.notification_preferences (
 account_id uuid PRIMARY KEY REFERENCES app.accounts(id), revision bigint NOT NULL DEFAULT 1 CHECK(revision BETWEEN 1 AND 9007199254740991),
 promotions_in_app boolean NOT NULL DEFAULT false, consent_epoch bigint NOT NULL CHECK(consent_epoch>0),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(), updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE TABLE app.notification_work (
 id uuid PRIMARY KEY, source_id uuid NOT NULL REFERENCES app.notification_sources(id), account_id uuid NOT NULL REFERENCES app.accounts(id),
 publication_event_id uuid, channel text NOT NULL DEFAULT 'in_app' CHECK(channel='in_app'),
 consent_epoch bigint NOT NULL CHECK(consent_epoch>0), preference_revision bigint NOT NULL CHECK(preference_revision>0), opted_in boolean NOT NULL,
 state text NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','held','in_app_stored','suppressed','failed_unresolved')),
 reason text NOT NULL DEFAULT '' CHECK(reason IN ('','unclassified','source_unavailable','recipient_unavailable','recovery','binding_mismatch','opted_out','consent_epoch','frequency_cap','technical_failure','retry_exhausted','hold_exhausted','invalid_contract')),
 generation bigint NOT NULL DEFAULT 0 CHECK(generation>=0), failures integer NOT NULL DEFAULT 0 CHECK(failures BETWEEN 0 AND 5),
 holds integer NOT NULL DEFAULT 0 CHECK(holds BETWEEN 0 AND 24),
 next_at timestamptz NOT NULL DEFAULT clock_timestamp(), created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 UNIQUE(source_id,account_id,channel), UNIQUE(id,account_id),
 FOREIGN KEY(publication_event_id,account_id) REFERENCES app.announcement_recipients(event_id,account_id)
);
CREATE INDEX notification_work_account ON app.notification_work(account_id,id);
CREATE INDEX notification_work_publication ON app.notification_work(publication_event_id,account_id);
CREATE INDEX notification_work_due ON app.notification_work(next_at,id) WHERE state IN ('pending','held');
CREATE TABLE app.notification_inbox (
 id uuid PRIMARY KEY, account_id uuid NOT NULL, policy_version integer NOT NULL CHECK(policy_version=1),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(), UNIQUE(id,account_id),
 FOREIGN KEY(id,account_id) REFERENCES app.notification_work(id,account_id)
);
CREATE INDEX notification_inbox_page ON app.notification_inbox(account_id,created_at DESC,id DESC);
CREATE TABLE app.notification_reads (
 id uuid PRIMARY KEY, account_id uuid NOT NULL, created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 FOREIGN KEY(id,account_id) REFERENCES app.notification_inbox(id,account_id)
);
CREATE INDEX notification_reads_account ON app.notification_reads(account_id,id);
CREATE TABLE app.notification_commands (
 account_id uuid NOT NULL REFERENCES app.accounts(id), command_key uuid NOT NULL, kind text NOT NULL CHECK(kind IN ('preferences','read')),
 request_hash bytea NOT NULL CHECK(octet_length(request_hash)=32), result bytea NOT NULL CHECK(octet_length(result)<=8192),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(), PRIMARY KEY(account_id,command_key)
);
CREATE TABLE app.notification_schedules (
 work_id uuid NOT NULL REFERENCES app.notification_work(id), generation bigint NOT NULL CHECK(generation>0),
 msg_id bigint UNIQUE NOT NULL, created_at timestamptz NOT NULL DEFAULT clock_timestamp(), PRIMARY KEY(work_id,generation)
);
CREATE TABLE app.notification_attempts (
 work_id uuid NOT NULL, generation bigint NOT NULL, read_count integer NOT NULL CHECK(read_count>0), msg_id bigint NOT NULL,
 source_hash bytea NOT NULL CHECK(octet_length(source_hash)=32), recovery_epoch bigint NOT NULL CHECK(recovery_epoch>0),
 account_revision bigint NOT NULL CHECK(account_revision>=0), preference_revision bigint NOT NULL CHECK(preference_revision>0),
 state text NOT NULL CHECK(state IN ('held','in_app_stored','suppressed','failed_unresolved')),
 reason text NOT NULL CHECK(reason IN ('','unclassified','source_unavailable','recipient_unavailable','recovery','binding_mismatch','opted_out','consent_epoch','frequency_cap','technical_failure','retry_exhausted','hold_exhausted','invalid_contract')),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(), PRIMARY KEY(work_id,generation,read_count),
 FOREIGN KEY(work_id,generation) REFERENCES app.notification_schedules(work_id,generation)
);
CREATE INDEX notification_attempt_message ON app.notification_attempts(msg_id,read_count);
ALTER TABLE app.notification_schedules ADD UNIQUE(work_id,generation,msg_id);
ALTER TABLE app.notification_attempts ADD FOREIGN KEY(work_id,generation,msg_id) REFERENCES app.notification_schedules(work_id,generation,msg_id);
CREATE TABLE app.notification_queue_rejections (
 msg_id bigint PRIMARY KEY, read_count integer NOT NULL CHECK(read_count>0),
 message_hash bytea NOT NULL CHECK(octet_length(message_hash)=32),
 reason text NOT NULL CHECK(reason='invalid_contract'), created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE FUNCTION app.notification_mutable_identity() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF TG_TABLE_NAME='notification_preferences' THEN
  IF NEW.account_id<>OLD.account_id OR NEW.created_at<>OLD.created_at OR NEW.revision<>OLD.revision+1 THEN RAISE EXCEPTION 'invalid notification preference revision'; END IF;
 ELSE
  IF ROW(NEW.id,NEW.source_id,NEW.account_id,NEW.publication_event_id,NEW.channel,NEW.consent_epoch,NEW.preference_revision,NEW.opted_in,NEW.created_at)
   IS DISTINCT FROM ROW(OLD.id,OLD.source_id,OLD.account_id,OLD.publication_event_id,OLD.channel,OLD.consent_epoch,OLD.preference_revision,OLD.opted_in,OLD.created_at)
   OR NEW.generation<OLD.generation OR NEW.failures<OLD.failures OR NEW.holds<OLD.holds
   OR (OLD.state IN ('in_app_stored','suppressed','failed_unresolved') AND NEW.state<>OLD.state)
  THEN RAISE EXCEPTION 'immutable notification identity'; END IF;
 END IF;
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION app.notification_mutable_identity() FROM PUBLIC;
CREATE TRIGGER notification_preference_cas BEFORE UPDATE ON app.notification_preferences FOR EACH ROW EXECUTE FUNCTION app.notification_mutable_identity();
CREATE TRIGGER notification_work_identity BEFORE UPDATE ON app.notification_work FOR EACH ROW EXECUTE FUNCTION app.notification_mutable_identity();
CREATE FUNCTION app.notification_work_source() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
DECLARE s app.notification_sources;
BEGIN
 SELECT * INTO s FROM app.notification_sources WHERE id=NEW.source_id;
 IF NOT FOUND THEN RAISE EXCEPTION 'missing notification source'; END IF;
 IF s.kind='purchase_effect' THEN
  IF NEW.publication_event_id IS NOT NULL OR NOT EXISTS(SELECT 1 FROM app.purchase_outbox o JOIN app.checkout_orders c ON c.id=o.order_id
   WHERE o.id=s.purchase_effect_id AND o.kind='purchase_notification' AND o.operation_id=s.operation_id AND c.id=s.resource_id AND c.student_id=NEW.account_id)
  THEN RAISE EXCEPTION 'invalid purchase recipient'; END IF;
 ELSE
  IF NEW.publication_event_id IS DISTINCT FROM s.publication_event_id OR NOT EXISTS(SELECT 1 FROM app.announcement_outbox o
   WHERE o.event_id=s.publication_event_id AND o.account_id=NEW.account_id AND o.state='pending_delivery')
  THEN RAISE EXCEPTION 'invalid publication recipient'; END IF;
 END IF;
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION app.notification_work_source() FROM PUBLIC;
CREATE TRIGGER notification_work_source BEFORE INSERT ON app.notification_work FOR EACH ROW EXECUTE FUNCTION app.notification_work_source();

DO $$ DECLARE t text; BEGIN
 FOREACH t IN ARRAY ARRAY['notification_sources','notification_work','notification_preferences','notification_inbox','notification_reads','notification_commands','notification_schedules','notification_attempts','notification_queue_rejections'] LOOP
  EXECUTE format('ALTER TABLE app.%I ENABLE ROW LEVEL SECURITY',t);
  EXECUTE format('ALTER TABLE app.%I FORCE ROW LEVEL SECURITY',t);
  EXECUTE format('CREATE POLICY %I ON app.%I TO lawyerbano_runtime,lawyerbano_owner USING(true) WITH CHECK(true)',t||'_backend',t);
  EXECUTE format('GRANT SELECT ON app.%I TO lawyerbano_runtime',t);
  IF t NOT IN ('notification_work','notification_preferences') THEN
   EXECUTE format('CREATE TRIGGER %I BEFORE UPDATE OR DELETE ON app.%I FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version()',t||'_immutable',t);
  END IF;
 END LOOP;
END $$;
GRANT INSERT ON app.notification_sources,app.notification_work,app.notification_preferences,app.notification_inbox,app.notification_reads,app.notification_commands,app.notification_attempts TO lawyerbano_runtime;
GRANT UPDATE(revision,promotions_in_app,consent_epoch,updated_at) ON app.notification_preferences TO lawyerbano_runtime;
GRANT UPDATE(state,reason,generation,failures,holds,next_at) ON app.notification_work TO lawyerbano_runtime;

SELECT lawyerbano_bootstrap.create_queue('lawyerbano_notifications');
CREATE FUNCTION app.enqueue_notification(work uuid) RETURNS bigint LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE w app.notification_work; queued bigint;
BEGIN
 SELECT * INTO w FROM app.notification_work WHERE id=work FOR UPDATE;
 IF NOT FOUND OR w.state NOT IN ('pending','held') OR w.next_at>clock_timestamp() THEN RAISE EXCEPTION 'notification not due'; END IF;
 SELECT s.msg_id INTO queued FROM app.notification_schedules s JOIN pgmq.q_lawyerbano_notifications q ON q.msg_id=s.msg_id WHERE s.work_id=work AND s.generation=w.generation;
 IF FOUND THEN RETURN queued; END IF;
 SELECT pgmq.send('lawyerbano_notifications',jsonb_build_object('kind','notification_project','operation_key',work::text)) INTO queued;
 UPDATE app.notification_work SET generation=generation+1 WHERE id=work;
 INSERT INTO app.notification_schedules(work_id,generation,msg_id) VALUES(work,w.generation+1,queued);
 RETURN queued;
END $$;
CREATE FUNCTION app.read_notification() RETURNS TABLE(msg_id bigint,read_count integer,message jsonb) LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 SELECT msg_id,read_ct,message FROM pgmq.read('lawyerbano_notifications',30,1);
$$;
CREATE FUNCTION app.fence_notification(work uuid,id bigint,delivery integer,generation bigint) RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE q record;
BEGIN
 SELECT * INTO q FROM pgmq.q_lawyerbano_notifications WHERE msg_id=id FOR UPDATE;
 RETURN FOUND AND q.read_ct=delivery AND q.vt>clock_timestamp() AND q.message=jsonb_build_object('kind','notification_project','operation_key',work::text)
 AND EXISTS(SELECT 1 FROM app.notification_schedules s JOIN app.notification_work w ON w.id=s.work_id AND w.generation=s.generation
 WHERE s.work_id=work AND s.generation=fence_notification.generation AND s.msg_id=fence_notification.id);
END $$;
CREATE FUNCTION app.archive_notification(work uuid,id bigint,delivery integer) RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE gen bigint;
BEGIN
 SELECT generation INTO gen FROM app.notification_schedules WHERE work_id=work AND msg_id=id;
 IF NOT FOUND OR NOT app.fence_notification(work,id,delivery,gen) OR NOT EXISTS(SELECT 1 FROM app.notification_attempts a WHERE a.work_id=work AND a.generation=gen AND a.msg_id=id AND a.read_count=delivery) THEN RETURN false; END IF;
 RETURN pgmq.archive('lawyerbano_notifications',id);
END $$;
CREATE FUNCTION app.fence_notification_archive(work uuid,id bigint,delivery integer,generation bigint) RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE q record;
BEGIN
 SELECT * INTO q FROM pgmq.a_lawyerbano_notifications WHERE msg_id=id FOR SHARE;
 RETURN FOUND AND q.read_ct=delivery AND q.vt>clock_timestamp() AND q.message=jsonb_build_object('kind','notification_project','operation_key',work::text)
 AND EXISTS(SELECT 1 FROM app.notification_schedules s JOIN app.notification_work w ON w.id=s.work_id AND w.generation=s.generation
 JOIN app.notification_sources source ON source.id=w.source_id
 JOIN app.notification_attempts a ON a.work_id=w.id AND a.generation=s.generation AND a.msg_id=s.msg_id AND a.read_count=delivery AND a.source_hash=source.binding_hash
 WHERE s.work_id=work AND s.generation=fence_notification_archive.generation AND s.msg_id=fence_notification_archive.id);
END $$;
CREATE FUNCTION app.quarantine_notification(id bigint,delivery integer) RETURNS boolean LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE q record;
BEGIN
 SELECT * INTO q FROM pgmq.q_lawyerbano_notifications WHERE msg_id=id FOR UPDATE;
 IF NOT FOUND OR q.read_ct<>delivery OR q.vt<=clock_timestamp() THEN RETURN false; END IF;
 IF EXISTS(SELECT 1 FROM app.notification_schedules s JOIN app.notification_work w ON w.id=s.work_id AND w.generation=s.generation
 WHERE s.msg_id=quarantine_notification.id AND q.message=jsonb_build_object('kind','notification_project','operation_key',w.id::text)) THEN RETURN false; END IF;
 INSERT INTO app.notification_queue_rejections(msg_id,read_count,message_hash,reason) VALUES(id,delivery,sha256(convert_to(q.message::text,'UTF8')),'invalid_contract');
 RETURN pgmq.archive('lawyerbano_notifications',id);
END $$;
REVOKE ALL ON FUNCTION app.enqueue_notification(uuid),app.read_notification(),app.fence_notification(uuid,bigint,integer,bigint),app.archive_notification(uuid,bigint,integer),app.quarantine_notification(bigint,integer),app.fence_notification_archive(uuid,bigint,integer,bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.enqueue_notification(uuid),app.read_notification(),app.fence_notification(uuid,bigint,integer,bigint),app.archive_notification(uuid,bigint,integer),app.quarantine_notification(bigint,integer),app.fence_notification_archive(uuid,bigint,integer,bigint) TO lawyerbano_runtime;
