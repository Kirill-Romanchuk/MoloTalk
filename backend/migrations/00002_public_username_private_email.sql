-- +goose Up
ALTER TABLE users DROP CONSTRAINT users_identifier_check;
ALTER TABLE users RENAME COLUMN identifier TO username;
ALTER TABLE users RENAME CONSTRAINT users_identifier_key TO users_username_key;

ALTER TABLE users
  ADD CONSTRAINT users_username_check CHECK (username COLLATE "C" ~ '^[a-z][a-z0-9_]{2,31}$'),
  ADD COLUMN email text NOT NULL,
  ADD CONSTRAINT users_email_key UNIQUE (email),
  ADD CONSTRAINT users_email_check CHECK (
    char_length(email) <= 254 AND email = lower(email)
    AND email COLLATE "C" ~ '^[!-?A-~]+@[!-?A-~]+$'
  );

-- +goose Down
ALTER TABLE users DROP COLUMN email, DROP CONSTRAINT users_username_check;
ALTER TABLE users RENAME CONSTRAINT users_username_key TO users_identifier_key;
ALTER TABLE users RENAME COLUMN username TO identifier;
ALTER TABLE users
  ADD CONSTRAINT users_identifier_check CHECK (
    length(identifier) BETWEEN 1 AND 254 AND identifier = lower(identifier)
  );
