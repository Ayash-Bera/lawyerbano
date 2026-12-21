CREATE TABLE app.media_publications (
 operation_id uuid PRIMARY KEY REFERENCES app.live_operations(id),
 recording_id uuid NOT NULL REFERENCES app.media_recordings(id),
 epoch bigint NOT NULL CHECK(epoch>0),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 65536),
 body_sha256 bytea NOT NULL CHECK(octet_length(body_sha256)=32)
);
CREATE INDEX media_publication_recording ON app.media_publications(recording_id,operation_id);
ALTER TABLE app.media_publications ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.media_publications FORCE ROW LEVEL SECURITY;
CREATE POLICY media_publications_runtime ON app.media_publications TO lawyerbano_runtime USING(true) WITH CHECK(true);
CREATE POLICY media_publications_owner ON app.media_publications TO lawyerbano_owner USING(true) WITH CHECK(true);
GRANT SELECT,INSERT ON app.media_publications TO lawyerbano_runtime;
CREATE TRIGGER media_publications_immutable BEFORE UPDATE OR DELETE ON app.media_publications
 FOR EACH ROW EXECUTE FUNCTION app.protect_media_history();
CREATE TRIGGER media_publications_revision AFTER INSERT ON app.media_publications
 FOR EACH ROW EXECUTE FUNCTION app.bump_live_revision();
