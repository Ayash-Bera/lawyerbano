REVOKE UPDATE(email_receipt,push_receipt,provider_binding,generation,first_attempt_at,lease_until,next_attempt_at)
 ON app.announcement_outbox FROM lawyerbano_runtime;
DROP TRIGGER announcement_outbox_immutable ON app.announcement_outbox;
DROP FUNCTION app.announcement_delivery_guard();
DROP INDEX app.announcement_delivery_due;
ALTER TABLE app.announcement_outbox DROP CONSTRAINT announcement_delivery_claim,
 DROP COLUMN delivery_status, DROP COLUMN email_key, DROP COLUMN push_key,
 DROP COLUMN email_receipt, DROP COLUMN push_receipt, DROP COLUMN provider_binding,
 DROP COLUMN generation, DROP COLUMN first_attempt_at, DROP COLUMN lease_until, DROP COLUMN next_attempt_at;
CREATE TRIGGER announcement_outbox_immutable BEFORE UPDATE OR DELETE ON app.announcement_outbox
 FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();
