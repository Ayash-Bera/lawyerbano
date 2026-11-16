CREATE TABLE app.finance_dispute_access (
 id uuid PRIMARY KEY REFERENCES app.financial_operations(id),
 dispute_id uuid NOT NULL REFERENCES app.finance_disputes(id),
 order_id uuid NOT NULL REFERENCES app.checkout_orders(id),
 actor_id uuid NOT NULL REFERENCES app.accounts(id),
 decision text NOT NULL CHECK(decision IN ('suspend','release_suspension')),
 reason text NOT NULL CHECK(length(reason) BETWEEN 1 AND 2000),
 revision bigint NOT NULL CHECK(revision>0),
 resulting_state bytea NOT NULL,
 decided_at timestamptz NOT NULL
);
CREATE INDEX finance_dispute_access_case ON app.finance_dispute_access(dispute_id,revision);
CREATE INDEX finance_dispute_access_order ON app.finance_dispute_access(order_id);
CREATE INDEX finance_dispute_access_actor ON app.finance_dispute_access(actor_id);
GRANT SELECT,INSERT ON app.finance_dispute_access TO lawyerbano_runtime;
ALTER TABLE app.finance_dispute_access ENABLE ROW LEVEL SECURITY;
CREATE POLICY finance_dispute_access_backend ON app.finance_dispute_access TO lawyerbano_runtime USING(true) WITH CHECK(true);
CREATE TRIGGER finance_dispute_access_immutable BEFORE UPDATE OR DELETE ON app.finance_dispute_access FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();
