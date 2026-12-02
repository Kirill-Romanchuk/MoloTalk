CREATE SCHEMA IF NOT EXISTS molotalk_e2e;

CREATE FUNCTION molotalk_e2e.block_attachment_link() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.filename = 'restart-recovery.png' AND OLD.channel_id IS NULL AND NEW.channel_id IS NOT NULL THEN
    RAISE EXCEPTION 'attachment link intentionally blocked in browser fixture';
  END IF;
  RETURN NEW;
END;
$$;

CREATE TRIGGER e2e_block_attachment_link
BEFORE UPDATE OF channel_id ON attachments
FOR EACH ROW EXECUTE FUNCTION molotalk_e2e.block_attachment_link();

CREATE FUNCTION molotalk_e2e.allow_attachment_recovery() RETURNS void
LANGUAGE plpgsql AS $$
BEGIN
  IF (SELECT count(*) FROM chat_attachment_commands c JOIN messages m ON m.id = c.message_id
      JOIN attachments a ON a.id::text = ANY(m.attachment_ids)
      JOIN media_attachment_reservations r ON r.id = a.message_reservation_id
      WHERE a.filename = 'restart-recovery.png' AND c.state = 'ACCEPTED'
        AND r.state = 'RESERVED' AND a.channel_id IS NULL) <> 1 THEN
    RAISE EXCEPTION 'expected one accepted message with an unconfirmed reservation';
  END IF;
  DROP TRIGGER e2e_block_attachment_link ON attachments;
END;
$$;

CREATE FUNCTION molotalk_e2e.check_attachment_recovery() RETURNS void
LANGUAGE plpgsql AS $$
BEGIN
  IF (SELECT count(*) FROM messages m JOIN attachments a ON a.id::text = ANY(m.attachment_ids)
      WHERE a.filename = 'restart-recovery.png') <> 1 OR
     (SELECT count(*) FROM chat_attachment_commands c JOIN messages m ON m.id = c.message_id
      JOIN attachments a ON a.id::text = ANY(m.attachment_ids)
      JOIN media_attachment_reservations r ON r.id = a.message_reservation_id
      WHERE a.filename = 'restart-recovery.png' AND c.state = 'LINKED'
        AND r.state = 'LINKED' AND a.channel_id = m.channel_id) <> 1 THEN
    RAISE EXCEPTION 'attachment recovery did not link exactly one saved message';
  END IF;
END;
$$;
