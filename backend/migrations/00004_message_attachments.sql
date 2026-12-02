-- +goose Up
CREATE TABLE chat_attachment_commands (
  id ulid PRIMARY KEY,
  channel_id ulid NOT NULL REFERENCES channels(id),
  author_id ulid NOT NULL REFERENCES users(id),
  client_message_id ulid NOT NULL,
  request_hash text NOT NULL,
  body text NOT NULL,
  attachment_ids varchar(26)[] NOT NULL CHECK (cardinality(attachment_ids) BETWEEN 1 AND 5),
  state text NOT NULL CHECK (state IN ('PREPARED', 'ACCEPTED', 'LINKED', 'REJECTED', 'RELEASED')),
  rejection text,
  message_id ulid UNIQUE REFERENCES messages(id),
  metadata jsonb,
  next_attempt_at timestamptz NOT NULL,
  attempt_count integer NOT NULL DEFAULT 0 CHECK (attempt_count BETWEEN 0 AND 5),
  CHECK ((message_id IS NOT NULL AND metadata IS NOT NULL) = (state IN ('ACCEPTED', 'LINKED'))),
  CHECK ((rejection IS NOT NULL) = (state IN ('REJECTED', 'RELEASED'))),
  UNIQUE (channel_id, author_id, client_message_id)
);

CREATE INDEX chat_attachment_pending_idx ON chat_attachment_commands(next_attempt_at, id)
  WHERE state IN ('PREPARED', 'ACCEPTED', 'REJECTED');

CREATE TABLE media_attachment_reservations (
  id ulid PRIMARY KEY,
  channel_id ulid REFERENCES channels(id),
  author_id ulid REFERENCES users(id),
  attachment_ids varchar(26)[],
  state text NOT NULL CHECK (state IN ('RESERVED', 'LINKED', 'RELEASED')),
  CHECK (state = 'RELEASED' OR
    (channel_id IS NOT NULL AND author_id IS NOT NULL AND attachment_ids IS NOT NULL AND
    cardinality(attachment_ids) BETWEEN 1 AND 5))
);

ALTER TABLE attachments
  ADD COLUMN message_reservation_id ulid REFERENCES media_attachment_reservations(id),
  ADD COLUMN message_download_until timestamptz,
  ADD CONSTRAINT message_reservation_purpose CHECK (
    (message_reservation_id IS NULL AND message_download_until IS NULL) OR purpose = 'MESSAGE_ATTACHMENT'
  );
CREATE INDEX media_attachment_reservation_idx ON attachments(message_reservation_id)
  WHERE message_reservation_id IS NOT NULL;
CREATE INDEX media_message_cleanup_idx ON attachments(upload_expires_at, id)
  WHERE purpose = 'MESSAGE_ATTACHMENT';

-- +goose Down
DROP INDEX media_message_cleanup_idx;
DROP INDEX media_attachment_reservation_idx;
ALTER TABLE attachments DROP CONSTRAINT message_reservation_purpose,
  DROP COLUMN message_download_until, DROP COLUMN message_reservation_id;
DROP TABLE media_attachment_reservations;
DROP TABLE chat_attachment_commands;
