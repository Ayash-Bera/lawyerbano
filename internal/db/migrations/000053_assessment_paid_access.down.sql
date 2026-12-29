DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM app.assessment_orders WHERE attempt_id IS NULL)
 OR EXISTS(SELECT 1 FROM app.assessment_attempts WHERE access_order_id IS NOT NULL)
 OR EXISTS(SELECT 1 FROM app.financial_operations WHERE kind='assessment_start')
 THEN RAISE EXCEPTION 'paid assessment history requires forward recovery; rollback refused'; END IF;
END $$;
DROP TRIGGER immutable_assessment_access ON app.assessment_attempts;
DROP FUNCTION app.immutable_assessment_access();
ALTER TABLE app.assessment_attempts DROP CONSTRAINT assessment_attempt_ownership;
ALTER TABLE app.assessment_attempts DROP COLUMN access_order_id, DROP COLUMN access_operation_id;
ALTER TABLE app.assessment_attempts ALTER COLUMN browser_hash SET NOT NULL;
ALTER TABLE app.assessment_attempts ADD CHECK((account_id IS NULL)=(bind_operation_id IS NULL));
ALTER TABLE app.assessment_orders ALTER COLUMN attempt_id SET NOT NULL;
