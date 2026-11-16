CREATE TABLE app.live_webhook_receipts (
 id uuid PRIMARY KEY,
 account_id text NOT NULL CHECK(octet_length(account_id) BETWEEN 1 AND 128),
 event text NOT NULL CHECK(octet_length(event) BETWEEN 1 AND 128),
 event_at timestamptz NOT NULL,
 signature_at timestamptz NOT NULL,
 received_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 body_hash bytea NOT NULL CHECK(octet_length(body_hash)=32),
 raw_ciphertext bytea NOT NULL CHECK(octet_length(raw_ciphertext) BETWEEN 29 AND 1048604),
 UNIQUE(account_id,body_hash)
);
CREATE TABLE app.live_webhook_queue (
 receipt_id uuid PRIMARY KEY REFERENCES app.live_webhook_receipts(id),
 message_id bigint UNIQUE NOT NULL CHECK(message_id>0)
);
CREATE FUNCTION app.protect_live_webhook() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN RAISE EXCEPTION 'live webhook evidence is immutable'; END $$;
CREATE TRIGGER live_webhook_immutable BEFORE UPDATE OR DELETE ON app.live_webhook_receipts
 FOR EACH ROW EXECUTE FUNCTION app.protect_live_webhook();
CREATE TRIGGER live_webhook_queue_immutable BEFORE UPDATE OR DELETE ON app.live_webhook_queue
 FOR EACH ROW EXECUTE FUNCTION app.protect_live_webhook();
CREATE FUNCTION app.enqueue_live_webhook(target uuid) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE message bigint;
BEGIN
 PERFORM id FROM app.live_webhook_receipts WHERE id=target FOR UPDATE;
 IF NOT FOUND THEN RAISE EXCEPTION 'live webhook not found'; END IF;
 SELECT message_id INTO message FROM app.live_webhook_queue WHERE receipt_id=target;
 IF FOUND THEN RETURN message; END IF;
 message:=pgmq.send('lawyerbano_jobs',jsonb_build_object('kind','live_webhook','operation_key',target::text));
 INSERT INTO app.live_webhook_queue(receipt_id,message_id) VALUES(target,message);
 RETURN message;
END $$;
REVOKE ALL ON FUNCTION app.protect_live_webhook(),app.enqueue_live_webhook(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.enqueue_live_webhook(uuid) TO lawyerbano_runtime;
GRANT SELECT,INSERT ON app.live_webhook_receipts TO lawyerbano_runtime;
-- Row locks require UPDATE privilege; the trigger rejects every update.
GRANT UPDATE(id) ON app.live_webhook_receipts TO lawyerbano_runtime;
GRANT SELECT ON app.live_webhook_queue TO lawyerbano_runtime;
ALTER TABLE app.live_webhook_receipts ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.live_webhook_queue ENABLE ROW LEVEL SECURITY;
CREATE POLICY live_webhook_backend ON app.live_webhook_receipts TO lawyerbano_runtime USING(true) WITH CHECK(true);
CREATE POLICY live_webhook_queue_backend ON app.live_webhook_queue TO lawyerbano_runtime USING(true);
