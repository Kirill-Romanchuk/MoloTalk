-- Installed only in the isolated browser test database.
CREATE SCHEMA molotalk_e2e;
CREATE SEQUENCE molotalk_e2e.avatar_commit_attempt;

CREATE FUNCTION molotalk_e2e.reject_first_avatar_commit()
RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF OLD.status = 'VALIDATING' AND NEW.status = 'READY'
     AND NEW.filename = 'avatar-commit-fault.jpg' THEN
    -- Sequence increments survive rollback, so the next validation attempt can commit.
    IF nextval('molotalk_e2e.avatar_commit_attempt') = 1 THEN
      RAISE EXCEPTION 'injected avatar commit failure';
    END IF;
  END IF;
  RETURN NEW;
END;
$$;

CREATE TRIGGER avatar_commit_fault
BEFORE UPDATE OF status ON attachments
FOR EACH ROW EXECUTE FUNCTION molotalk_e2e.reject_first_avatar_commit();

CREATE FUNCTION molotalk_e2e.check_avatar_commit_retry()
RETURNS void LANGUAGE plpgsql AS $$
BEGIN
  IF NOT (SELECT is_called AND last_value = 2 FROM molotalk_e2e.avatar_commit_attempt) THEN
    RAISE EXCEPTION 'expected one rejected avatar commit and one retry';
  END IF;
END;
$$;
