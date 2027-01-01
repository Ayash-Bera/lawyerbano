DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM app.assessment_resources) OR EXISTS(SELECT 1 FROM app.assessment_resource_grants)
 THEN RAISE EXCEPTION 'commercial history requires forward recovery'; END IF;
END $$;
DROP TABLE app.assessment_resource_grants;
DROP FUNCTION app.immutable_assessment_resource_grant();
DROP TABLE app.assessment_resources;
