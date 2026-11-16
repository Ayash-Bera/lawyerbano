ALTER TABLE app.checkout_orders ADD COLUMN reconcile_enqueued_at timestamptz;
ALTER TABLE app.payment_events ADD COLUMN reconcile_enqueued_at timestamptz;
CREATE INDEX payment_order_schedule ON app.checkout_orders(reconcile_enqueued_at,id) WHERE dispatch_state IN ('unknown','associated');
CREATE TABLE app.payment_reconcile_requests (
 id uuid PRIMARY KEY, student_id uuid NOT NULL REFERENCES app.accounts(id),
 order_id uuid NOT NULL REFERENCES app.checkout_orders(id),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
ALTER TABLE app.payment_reconcile_requests ENABLE ROW LEVEL SECURITY;
CREATE POLICY payment_reconcile_backend ON app.payment_reconcile_requests TO lawyerbano_runtime USING(true) WITH CHECK(true);
GRANT SELECT,INSERT ON app.payment_reconcile_requests TO lawyerbano_runtime;

CREATE FUNCTION app.enqueue_payment_job(job_kind text, target uuid) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
 IF job_kind NOT IN ('payment_reconcile','payment_event') THEN RAISE EXCEPTION 'unsupported payment job'; END IF;
 RETURN pgmq.send('lawyerbano_jobs',jsonb_build_object('kind',job_kind,'operation_key',target::text));
END;
$$;
REVOKE ALL ON FUNCTION app.enqueue_payment_job(text,uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.enqueue_payment_job(text,uuid) TO lawyerbano_runtime;
