DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM app.certificate_capacity_reservations) OR EXISTS(SELECT 1 FROM app.certificate_capacity_charges)
 THEN RAISE EXCEPTION 'counted certificate history requires an approved recovery before downgrade'; END IF;
END $$;
DROP TRIGGER certificate_original_capacity ON app.certificate_operations;
DROP FUNCTION app.exhaust_expired_certificate_command_tasks(uuid);
DROP FUNCTION app.peek_certificate_job(bigint);
DROP TABLE app.certificate_command_channels;
DROP TABLE app.certificate_capacity_charges;
DROP TABLE app.certificate_capacity_reservations;
DROP FUNCTION app.protect_certificate_capacity_reservation();
DROP FUNCTION app.protect_certificate_command_channel();
DROP FUNCTION app.check_certificate_counted_capacity();
ALTER TABLE app.certificate_operations DROP CONSTRAINT certificate_operations_kind_check;
ALTER TABLE app.certificate_operations ADD CONSTRAINT certificate_operations_kind_check CHECK(kind IN('finalize','evaluate','render_reserve','render','revoke','reissue','correct_name'));
