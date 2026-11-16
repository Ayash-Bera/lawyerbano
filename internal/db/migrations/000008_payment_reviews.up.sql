CREATE TABLE app.payment_review_cases (
 id uuid PRIMARY KEY, order_id uuid NOT NULL REFERENCES app.checkout_orders(id),
 code text NOT NULL CHECK(code='duplicate_purchase'), payment_id text NOT NULL,
 winning_order_id uuid NOT NULL REFERENCES app.checkout_orders(id), winning_payment_id text NOT NULL,
 observation_id uuid NOT NULL REFERENCES app.payment_observations(id), opened_at timestamptz NOT NULL,
 UNIQUE(order_id,code,payment_id)
);
CREATE TRIGGER payment_review_immutable BEFORE UPDATE OR DELETE ON app.payment_review_cases FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();
ALTER TABLE app.payment_review_cases ENABLE ROW LEVEL SECURITY;
CREATE POLICY payment_review_backend ON app.payment_review_cases TO lawyerbano_runtime USING(true) WITH CHECK(true);
GRANT SELECT,INSERT ON app.payment_review_cases TO lawyerbano_runtime;
