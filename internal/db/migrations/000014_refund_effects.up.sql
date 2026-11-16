ALTER TABLE app.refund_observations DROP CONSTRAINT refund_observations_pkey;
ALTER TABLE app.refund_observations ADD PRIMARY KEY(id,refund_id);
CREATE TABLE app.refund_outbox (
 id uuid PRIMARY KEY,
 refund_id uuid NOT NULL REFERENCES app.refund_cases(id),
 order_id uuid NOT NULL REFERENCES app.checkout_orders(id),
 kind text NOT NULL CHECK(kind IN ('credit_note','refund_notification')),
 operation_id uuid NOT NULL REFERENCES app.financial_operations(id),
 payload bytea NOT NULL CHECK(octet_length(payload) BETWEEN 1 AND 131072),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 UNIQUE(refund_id,kind)
);
CREATE INDEX refund_outbox_order ON app.refund_outbox(order_id,id);
CREATE TRIGGER refund_outbox_immutable BEFORE UPDATE OR DELETE ON app.refund_outbox FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();
ALTER TABLE app.refund_outbox ENABLE ROW LEVEL SECURITY;
CREATE POLICY refund_outbox_backend ON app.refund_outbox TO lawyerbano_runtime USING(true) WITH CHECK(true);
GRANT SELECT,INSERT ON app.refund_outbox TO lawyerbano_runtime;
