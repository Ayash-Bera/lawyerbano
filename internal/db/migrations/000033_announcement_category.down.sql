DROP TRIGGER announcement_publication_receipt ON app.announcement_publications;
DROP FUNCTION app.announcement_publication_receipt();
DROP TRIGGER announcement_classification_required ON app.announcement_publications;
DROP FUNCTION app.announcement_classification_required();
ALTER TABLE app.announcement_publications
 DROP CONSTRAINT announcement_publication_command,
 DROP CONSTRAINT announcement_publication_operation,
 DROP CONSTRAINT announcement_classification_complete,
 DROP COLUMN category, DROP COLUMN command_key, DROP COLUMN request_hash, DROP COLUMN canonical_body, DROP COLUMN body_hash;
ALTER TABLE app.announcement_commands DROP CONSTRAINT announcement_command_binding;
