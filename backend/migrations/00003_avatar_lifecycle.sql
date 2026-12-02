-- +goose Up
ALTER TABLE attachments
  ADD COLUMN avatar_lease_id ulid,
  ADD COLUMN avatar_lease_until timestamptz,
  ADD COLUMN avatar_unlinked_at timestamptz,
  ADD CONSTRAINT avatar_lease_pair CHECK ((avatar_lease_id IS NULL) = (avatar_lease_until IS NULL));

CREATE TABLE avatar_validation_attempts (
  id ulid PRIMARY KEY,
  attachment_id ulid NOT NULL REFERENCES attachments(id) ON DELETE CASCADE,
  object_key text NOT NULL UNIQUE,
  thumbnail_key text NOT NULL UNIQUE,
  cleanup_after timestamptz NOT NULL
);

CREATE INDEX avatar_attempt_cleanup_idx ON avatar_validation_attempts(cleanup_after, id);
CREATE INDEX avatar_attachment_cleanup_idx ON attachments(upload_expires_at, id) WHERE purpose = 'AVATAR';

-- +goose Down
DROP INDEX avatar_attachment_cleanup_idx;
DROP TABLE avatar_validation_attempts;
ALTER TABLE attachments DROP CONSTRAINT avatar_lease_pair,
  DROP COLUMN avatar_unlinked_at,
  DROP COLUMN avatar_lease_until,
  DROP COLUMN avatar_lease_id;
