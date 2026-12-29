ALTER TABLE app.certificate_operations DROP CONSTRAINT certificate_operations_kind_check;
ALTER TABLE app.certificate_operations ADD CONSTRAINT certificate_operations_kind_check CHECK(kind IN('finalize','evaluate','render_reserve','render','revoke','reissue','correct_name','command_close','command_fence'));

CREATE TABLE app.certificate_capacity_reservations (
 root_operation_id uuid PRIMARY KEY REFERENCES app.certificate_operations(id),
 source_epoch bigint NOT NULL CHECK(source_epoch>0),
 actor_id uuid NOT NULL REFERENCES app.accounts(id),
 channel text NOT NULL CHECK(channel IN('certificate-finalize','certificate-family')),
 generation bigint NOT NULL CHECK(generation BETWEEN 1 AND 9007199254740991),
 graph_hash bytea NOT NULL CHECK(octet_length(graph_hash)=32),
 total_operations integer NOT NULL CHECK(total_operations BETWEEN 3 AND 500),
 total_receipts integer NOT NULL CHECK(total_receipts=2*total_operations),
 reserved_operations integer NOT NULL CHECK(reserved_operations BETWEEN 0 AND total_operations),
 reserved_receipts integer NOT NULL CHECK(reserved_receipts=2*reserved_operations),
 state text NOT NULL CHECK(state IN('open','closed','fenced')),
 UNIQUE(actor_id,channel,generation),
 UNIQUE(actor_id,channel,generation,root_operation_id),
 CHECK(state<>'fenced' OR reserved_operations=0),
 CHECK(state<>'closed' OR reserved_operations<=1)
);
CREATE TABLE app.certificate_capacity_charges (
 operation_id uuid PRIMARY KEY REFERENCES app.certificate_operations(id),
 root_operation_id uuid NOT NULL REFERENCES app.certificate_capacity_reservations(root_operation_id),
 node_id uuid NOT NULL UNIQUE CHECK(node_id=operation_id),
 kind text NOT NULL CHECK(kind IN('finalize','evaluate','render_reserve','render','revoke','reissue','correct_name','command_close','command_fence')),
 component text NOT NULL CHECK(component IN('domain','domain_completion','arrival_fence')),
 intent_hash bytea NOT NULL CHECK(octet_length(intent_hash)=32),
 receipt_slots integer NOT NULL CHECK(receipt_slots=2)
);
CREATE INDEX certificate_capacity_charges_root ON app.certificate_capacity_charges(root_operation_id,operation_id);
CREATE TABLE app.certificate_command_channels (
 actor_id uuid NOT NULL REFERENCES app.accounts(id),
 channel text NOT NULL CHECK(channel IN('certificate-finalize','certificate-family')),
 generation bigint NOT NULL CHECK(generation BETWEEN 1 AND 9007199254740991),
 root_operation_id uuid NOT NULL REFERENCES app.certificate_capacity_reservations(root_operation_id),
 state text NOT NULL CHECK(state IN('open','closed','fenced')),
 PRIMARY KEY(actor_id,channel),
 FOREIGN KEY(actor_id,channel,generation,root_operation_id) REFERENCES app.certificate_capacity_reservations(actor_id,channel,generation,root_operation_id)
);
CREATE INDEX certificate_command_channels_root ON app.certificate_command_channels(root_operation_id);

CREATE FUNCTION app.protect_certificate_capacity_reservation() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF TG_OP='DELETE' OR OLD.state='fenced' OR
 (NEW.root_operation_id,NEW.source_epoch,NEW.actor_id,NEW.channel,NEW.generation,NEW.graph_hash,NEW.total_operations,NEW.total_receipts)
 IS DISTINCT FROM (OLD.root_operation_id,OLD.source_epoch,OLD.actor_id,OLD.channel,OLD.generation,OLD.graph_hash,OLD.total_operations,OLD.total_receipts)
 OR NEW.reserved_operations>OLD.reserved_operations
 OR NOT ((OLD.state='open' AND NEW.state IN('open','closed')) OR (OLD.state='closed' AND NEW.state IN('closed','fenced')))
 THEN RAISE EXCEPTION 'invalid certificate reservation transition'; END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER certificate_capacity_reservation_transition BEFORE UPDATE OR DELETE ON app.certificate_capacity_reservations FOR EACH ROW EXECUTE FUNCTION app.protect_certificate_capacity_reservation();
CREATE TRIGGER certificate_capacity_charge_immutable BEFORE UPDATE OR DELETE ON app.certificate_capacity_charges FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();
CREATE FUNCTION app.protect_certificate_command_channel() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF TG_OP='DELETE' OR (NEW.actor_id,NEW.channel) IS DISTINCT FROM (OLD.actor_id,OLD.channel)
 OR NOT ((OLD.state='open' AND NEW.state='closed' AND NEW.generation=OLD.generation AND NEW.root_operation_id=OLD.root_operation_id)
 OR (OLD.state='closed' AND NEW.state='fenced' AND NEW.generation=OLD.generation AND NEW.root_operation_id=OLD.root_operation_id)
 OR (OLD.state='fenced' AND NEW.state='open' AND NEW.generation=OLD.generation+1 AND NEW.root_operation_id<>OLD.root_operation_id))
 THEN RAISE EXCEPTION 'invalid certificate channel transition'; END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER certificate_command_channel_transition BEFORE UPDATE OR DELETE ON app.certificate_command_channels FOR EACH ROW EXECUTE FUNCTION app.protect_certificate_command_channel();
CREATE FUNCTION app.check_certificate_counted_capacity() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
DECLARE originals bigint; reserved bigint;
BEGIN
 -- A row write also rejects stale repeatable-read snapshots.
 UPDATE app.certificate_guard SET revision=revision WHERE singleton;
 SELECT count(*) INTO originals FROM app.certificate_operations;
 SELECT coalesce(sum(reserved_operations),0) INTO reserved FROM app.certificate_capacity_reservations;
 IF originals+reserved>500 OR 2*(originals+reserved)>1000 THEN RAISE EXCEPTION 'certificate counted capacity exhausted'; END IF;
 RETURN NULL;
END $$;
CREATE CONSTRAINT TRIGGER certificate_original_capacity AFTER INSERT ON app.certificate_operations DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION app.check_certificate_counted_capacity();
CREATE CONSTRAINT TRIGGER certificate_reserved_capacity AFTER INSERT OR UPDATE ON app.certificate_capacity_reservations DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION app.check_certificate_counted_capacity();
REVOKE ALL ON FUNCTION app.protect_certificate_capacity_reservation(),app.protect_certificate_command_channel(),app.check_certificate_counted_capacity() FROM PUBLIC;
DO $$ DECLARE tab text; BEGIN
 FOREACH tab IN ARRAY ARRAY['certificate_capacity_reservations','certificate_capacity_charges','certificate_command_channels'] LOOP
  EXECUTE format('ALTER TABLE app.%I ENABLE ROW LEVEL SECURITY',tab);
  EXECUTE format('ALTER TABLE app.%I FORCE ROW LEVEL SECURITY',tab);
  EXECUTE format('CREATE POLICY certificate_backend ON app.%I TO lawyerbano_runtime USING(true) WITH CHECK(true)',tab);
  EXECUTE format('CREATE POLICY certificate_owner ON app.%I TO lawyerbano_owner USING(true) WITH CHECK(true)',tab);
  EXECUTE format('GRANT SELECT,INSERT ON app.%I TO lawyerbano_runtime',tab);
 END LOOP;
END $$;
GRANT UPDATE(reserved_operations,reserved_receipts,state) ON app.certificate_capacity_reservations TO lawyerbano_runtime;
GRANT UPDATE(generation,root_operation_id,state) ON app.certificate_command_channels TO lawyerbano_runtime;
CREATE FUNCTION app.exhaust_expired_certificate_command_tasks(root uuid) RETURNS void LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
 PERFORM 1 FROM app.certificate_guard WHERE singleton FOR UPDATE;
 UPDATE app.certificate_tasks t SET state='exhausted'
 FROM app.certificate_capacity_charges c
 WHERE c.operation_id=t.source_operation AND c.root_operation_id=root
 AND t.state IN('pending','running') AND t.admission_until<=clock_timestamp();
END $$;
REVOKE ALL ON FUNCTION app.exhaust_expired_certificate_command_tasks(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.exhaust_expired_certificate_command_tasks(uuid) TO lawyerbano_runtime;
CREATE FUNCTION app.peek_certificate_job(after_message bigint) RETURNS TABLE(task_id uuid,msg_id bigint,own_operation text)
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 SELECT t.id,q.msg_id,coalesce((SELECT o.id::text FROM app.certificate_operations o WHERE o.task_id=t.id AND o.state<>'confirmed' LIMIT 1),'')
 FROM app.certificate_tasks t JOIN pgmq.q_lawyerbano_jobs q ON q.msg_id=t.msg_id
 WHERE q.vt<=clock_timestamp() AND t.state IN('pending','running','complete')
 ORDER BY (q.msg_id<=after_message),q.msg_id LIMIT 1;
$$;
REVOKE ALL ON FUNCTION app.peek_certificate_job(bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.peek_certificate_job(bigint) TO lawyerbano_runtime;
