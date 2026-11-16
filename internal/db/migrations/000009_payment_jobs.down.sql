DROP FUNCTION app.enqueue_payment_job(text,uuid);
DROP TABLE app.payment_reconcile_requests;
DROP INDEX app.payment_order_schedule;
ALTER TABLE app.payment_events DROP COLUMN reconcile_enqueued_at;
ALTER TABLE app.checkout_orders DROP COLUMN reconcile_enqueued_at;
