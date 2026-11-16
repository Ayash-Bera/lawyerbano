CREATE TABLE app.live_guard (
 singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton),
 revision bigint NOT NULL DEFAULT 1 CHECK(revision>0)
);
INSERT INTO app.live_guard(singleton) VALUES(true);
CREATE TABLE app.live_operations (
 id uuid PRIMARY KEY,kind text NOT NULL CHECK(kind ~ '^[a-z][a-z0-9_]{0,63}$'),
 actor_id uuid NOT NULL REFERENCES app.accounts(id),
 resource_kind text NOT NULL CHECK(resource_kind ~ '^[a-z][a-z0-9_]{0,63}$'),resource_id uuid NOT NULL,
 epoch bigint NOT NULL CHECK(epoch>0),request_hash bytea NOT NULL CHECK(octet_length(request_hash)=32),
 intent_body bytea NOT NULL CHECK(octet_length(intent_body) BETWEEN 1 AND 131072),
 result_body bytea CHECK(octet_length(result_body) BETWEEN 1 AND 131072),
 state text NOT NULL DEFAULT 'prepared' CHECK(state IN('prepared','applied','confirmed')),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),confirmed_at timestamptz,
 CHECK((state='prepared')=(result_body IS NULL)),CHECK((state='confirmed')=(confirmed_at IS NOT NULL))
);
CREATE INDEX live_operations_pending ON app.live_operations(created_at,id) WHERE state<>'confirmed';
CREATE INDEX live_operations_actor ON app.live_operations(actor_id,id);
CREATE INDEX live_operations_resource ON app.live_operations(resource_kind,resource_id,id);
CREATE FUNCTION app.protect_live_operation() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF TG_OP='DELETE' THEN RAISE EXCEPTION 'live operations are immutable'; END IF;
 IF (NEW.id,NEW.kind,NEW.actor_id,NEW.resource_kind,NEW.resource_id,NEW.epoch,NEW.request_hash,NEW.intent_body,NEW.created_at)
 IS DISTINCT FROM (OLD.id,OLD.kind,OLD.actor_id,OLD.resource_kind,OLD.resource_id,OLD.epoch,OLD.request_hash,OLD.intent_body,OLD.created_at)
 OR NOT ((OLD.state='prepared' AND NEW.state='applied' AND NEW.confirmed_at IS NULL)
 OR (OLD.state='applied' AND NEW.state='confirmed' AND NEW.result_body=OLD.result_body)) THEN
  RAISE EXCEPTION 'invalid live operation transition';
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER live_operation_immutable BEFORE UPDATE OR DELETE ON app.live_operations FOR EACH ROW EXECUTE FUNCTION app.protect_live_operation();
CREATE FUNCTION app.bump_live_revision() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN UPDATE app.live_guard SET revision=revision+1 WHERE singleton; RETURN NEW; END $$;
CREATE TRIGGER live_operation_revision AFTER INSERT OR UPDATE ON app.live_operations FOR EACH ROW EXECUTE FUNCTION app.bump_live_revision();
CREATE FUNCTION app.lock_live_guard() RETURNS bigint
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 SELECT revision FROM app.live_guard WHERE singleton FOR UPDATE;
$$;
REVOKE ALL ON FUNCTION app.protect_live_operation(),app.bump_live_revision(),app.lock_live_guard() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.lock_live_guard() TO lawyerbano_runtime;
GRANT SELECT ON app.live_guard,app.live_operations TO lawyerbano_runtime;
GRANT INSERT ON app.live_operations TO lawyerbano_runtime;
GRANT UPDATE(state,result_body,confirmed_at) ON app.live_operations TO lawyerbano_runtime;
ALTER TABLE app.live_guard ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.live_operations ENABLE ROW LEVEL SECURITY;
CREATE POLICY live_guard_backend ON app.live_guard TO lawyerbano_runtime USING(true);
CREATE POLICY live_operation_backend ON app.live_operations TO lawyerbano_runtime USING(true) WITH CHECK(true);
