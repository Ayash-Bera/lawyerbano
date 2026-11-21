CREATE TABLE app.discussion_questions (
 id uuid PRIMARY KEY, batch_id uuid NOT NULL REFERENCES app.batches(id), owner_id uuid NOT NULL REFERENCES app.accounts(id),
 title text NOT NULL CHECK(length(btrim(title)) BETWEEN 1 AND 160), body text NOT NULL CHECK(length(btrim(body)) BETWEEN 1 AND 4000),
 revision bigint NOT NULL CHECK(revision BETWEEN 1 AND 9007199254740991), hidden boolean NOT NULL DEFAULT false,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(), updated_at timestamptz NOT NULL DEFAULT clock_timestamp(), UNIQUE(id,batch_id)
);
CREATE INDEX discussion_question_batch ON app.discussion_questions(batch_id,id);
CREATE INDEX discussion_question_owner ON app.discussion_questions(owner_id,id);
CREATE TABLE app.discussion_replies (
 id uuid PRIMARY KEY, question_id uuid NOT NULL, batch_id uuid NOT NULL, author_id uuid NOT NULL REFERENCES app.accounts(id),
 body text NOT NULL CHECK(length(btrim(body)) BETWEEN 1 AND 4000), hidden boolean NOT NULL DEFAULT false,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(), UNIQUE(id,question_id,batch_id),
 FOREIGN KEY(question_id,batch_id) REFERENCES app.discussion_questions(id,batch_id)
);
CREATE INDEX discussion_reply_question ON app.discussion_replies(question_id,batch_id,id);
CREATE INDEX discussion_reply_author ON app.discussion_replies(author_id,id);
CREATE TABLE app.discussion_history (
 id uuid PRIMARY KEY, question_id uuid NOT NULL, batch_id uuid NOT NULL, reply_id uuid,
 actor_id uuid NOT NULL REFERENCES app.accounts(id), kind text NOT NULL CHECK(kind IN('ask','edit','reply','edit_reply','moderate')),
 revision bigint NOT NULL CHECK(revision>0), title text NOT NULL, body text NOT NULL, hidden boolean NOT NULL,
 reason text NOT NULL DEFAULT '' CHECK(length(reason)<=1000 AND (kind<>'moderate' OR length(btrim(reason))>0)),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(), UNIQUE(question_id,revision),
 FOREIGN KEY(question_id,batch_id) REFERENCES app.discussion_questions(id,batch_id),
 FOREIGN KEY(reply_id,question_id,batch_id) REFERENCES app.discussion_replies(id,question_id,batch_id)
);
CREATE INDEX discussion_history_page ON app.discussion_history(question_id,id);
CREATE INDEX discussion_history_reply ON app.discussion_history(reply_id,question_id,batch_id);
CREATE INDEX discussion_history_actor ON app.discussion_history(actor_id);
CREATE TABLE app.discussion_commands (
 actor_id uuid NOT NULL REFERENCES app.accounts(id), command_key uuid NOT NULL, request_hash bytea NOT NULL CHECK(octet_length(request_hash)=32),
 question_id uuid NOT NULL REFERENCES app.discussion_questions(id), result bytea NOT NULL,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(), PRIMARY KEY(actor_id,command_key)
);
CREATE INDEX discussion_command_question ON app.discussion_commands(question_id);
GRANT SELECT,INSERT ON app.discussion_questions,app.discussion_replies TO lawyerbano_runtime;
GRANT UPDATE(title,body,revision,hidden,updated_at) ON app.discussion_questions TO lawyerbano_runtime;
GRANT UPDATE(body,hidden) ON app.discussion_replies TO lawyerbano_runtime;
GRANT SELECT,INSERT ON app.discussion_history,app.discussion_commands TO lawyerbano_runtime;
ALTER TABLE app.discussion_questions ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.discussion_replies ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.discussion_history ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.discussion_commands ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.discussion_questions FORCE ROW LEVEL SECURITY;
ALTER TABLE app.discussion_replies FORCE ROW LEVEL SECURITY;
ALTER TABLE app.discussion_history FORCE ROW LEVEL SECURITY;
ALTER TABLE app.discussion_commands FORCE ROW LEVEL SECURITY;
CREATE POLICY discussion_questions_backend ON app.discussion_questions TO lawyerbano_runtime USING(true) WITH CHECK(true);
CREATE POLICY discussion_replies_backend ON app.discussion_replies TO lawyerbano_runtime USING(true) WITH CHECK(true);
CREATE POLICY discussion_history_backend ON app.discussion_history TO lawyerbano_runtime USING(true) WITH CHECK(true);
CREATE POLICY discussion_commands_backend ON app.discussion_commands TO lawyerbano_runtime USING(true) WITH CHECK(true);
CREATE TRIGGER discussion_history_immutable BEFORE UPDATE OR DELETE ON app.discussion_history FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();
CREATE TRIGGER discussion_commands_immutable BEFORE UPDATE OR DELETE ON app.discussion_commands FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();
CREATE FUNCTION app.discussion_identity_immutable() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF TG_TABLE_NAME='discussion_questions' THEN
  IF (NEW.id,NEW.batch_id,NEW.owner_id,NEW.created_at) IS DISTINCT FROM (OLD.id,OLD.batch_id,OLD.owner_id,OLD.created_at) THEN
   RAISE EXCEPTION 'discussion identity is immutable';
  END IF;
 ELSE
  IF (NEW.id,NEW.question_id,NEW.batch_id,NEW.author_id,NEW.created_at) IS DISTINCT FROM (OLD.id,OLD.question_id,OLD.batch_id,OLD.author_id,OLD.created_at) THEN
   RAISE EXCEPTION 'discussion identity is immutable';
  END IF;
 END IF;
 RETURN NEW;
END;
$$;
REVOKE ALL ON FUNCTION app.discussion_identity_immutable() FROM PUBLIC;
CREATE TRIGGER discussion_question_identity BEFORE UPDATE ON app.discussion_questions FOR EACH ROW EXECUTE FUNCTION app.discussion_identity_immutable();
CREATE TRIGGER discussion_reply_identity BEFORE UPDATE ON app.discussion_replies FOR EACH ROW EXECUTE FUNCTION app.discussion_identity_immutable();
