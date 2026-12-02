// Package postgres stores media metadata and coordinates claim and cleanup transactions.
package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/MoloTeam/MoloTalk/backend/internal/media"
)

type Store struct{ pool *pgxpool.Pool }

func New(pool *pgxpool.Pool) *Store              { return &Store{pool: pool} }
func (s *Store) Check(ctx context.Context) error { return dbError(s.pool.Ping(ctx)) }

const fields = `a.id::text, a.uploader_id::text, a.purpose, a.status, a.filename, a.content_type,
	a.size_bytes, a.created_at, a.upload_expires_at, COALESCE(a.temp_object_key, ''),
	a.object_key, COALESCE(a.thumbnail_key, ''), COALESCE(a.channel_id::text, ''),
	COALESCE(a.message_reservation_id::text, '')`

func scanAttachment(row pgx.Row, tail ...any) (media.Attachment, error) {
	var a media.Attachment
	args := []any{&a.ID, &a.Owner, &a.Purpose, &a.Status, &a.Filename, &a.ContentType, &a.Size, &a.CreatedAt,
		&a.ExpiresAt, &a.TempKey, &a.ObjectKey, &a.ThumbnailKey, &a.ChatID, &a.ReservationID}
	err := row.Scan(append(args, tail...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return media.Attachment{}, media.ErrNotFound
	}
	return a, dbError(err)
}

func (s *Store) Create(ctx context.Context, a media.Attachment) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO attachments (id, uploader_id, purpose, status, filename, content_type, size_bytes,
			created_at, upload_expires_at, temp_object_key, object_key)
		VALUES ($1,$2,$3,'UPLOADING',$4,$5,$6,$7,$8,$9,$10)`, a.ID, a.Owner, a.Purpose, a.Filename,
		a.ContentType, a.Size, a.CreatedAt, a.ExpiresAt, a.TempKey, a.ObjectKey)
	return dbError(err)
}

func (s *Store) MessageFile(ctx context.Context, id string) (media.Attachment, error) {
	return scanAttachment(s.pool.QueryRow(ctx, `SELECT `+fields+` FROM attachments a
		WHERE a.id = $1 AND a.purpose = 'MESSAGE_ATTACHMENT' AND a.status <> 'DELETING'`, id))
}

func (s *Store) ProtectDownload(ctx context.Context, attachment media.Attachment, expires time.Time) error {
	result, err := s.pool.Exec(ctx, `UPDATE attachments SET message_download_until = GREATEST(message_download_until, $5)
		WHERE id = $1 AND status = 'READY' AND object_key = $2 AND
		message_reservation_id IS NOT DISTINCT FROM NULLIF($3, '')::ulid AND
		channel_id IS NOT DISTINCT FROM NULLIF($4, '')::ulid`,
		attachment.ID, attachment.ObjectKey, attachment.ReservationID, attachment.ChatID, expires)
	if err != nil {
		return dbError(err)
	}
	if result.RowsAffected() != 1 {
		return media.ErrNotFound
	}
	return nil
}

func (s *Store) Visible(ctx context.Context, viewer, id string) (media.Attachment, error) {
	return scanAttachment(s.pool.QueryRow(ctx, `SELECT `+fields+` FROM attachments a
		WHERE a.id = $1 AND a.purpose = 'AVATAR' AND a.status <> 'DELETING'
		  AND (a.uploader_id = $2 OR a.status = 'READY' AND EXISTS (
			SELECT 1 FROM users u WHERE u.avatar_attachment_id = a.id))`, id, viewer))
}

func (s *Store) Claim(ctx context.Context, owner, id string, attempt media.Attempt, now time.Time) (media.Attachment, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return media.Attachment{}, dbError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var until *time.Time
	a, err := scanAttachment(tx.QueryRow(ctx, `SELECT `+fields+`, a.avatar_lease_until FROM attachments a
		WHERE a.id = $1 AND a.uploader_id = $2 AND a.status <> 'DELETING'
		FOR UPDATE`, id, owner), &until)
	if err != nil {
		return a, err
	}
	if a.Purpose == media.MessagePurpose && (a.ReservationID != "" || a.ChatID != "") {
		return a, media.ErrState
	}
	if a.Status == media.Ready {
		return a, nil
	}
	if a.Status == media.Rejected || !now.Before(a.ExpiresAt) || until != nil && now.Before(*until) {
		return media.Attachment{}, media.ErrState
	}
	if _, err := tx.Exec(ctx, `UPDATE attachments SET status = 'VALIDATING', avatar_lease_id = $2,
		avatar_lease_until = $3 WHERE id = $1`, id, attempt.ID, attempt.Until); err != nil {
		return media.Attachment{}, dbError(err)
	}
	attempt = attempt.ForPurpose(a.Purpose)
	if _, err := tx.Exec(ctx, `INSERT INTO avatar_validation_attempts
		(id, attachment_id, object_key, thumbnail_key, cleanup_after) VALUES ($1,$2,$3,$4,$5)`,
		attempt.ID, id, attempt.ObjectKey, attempt.ThumbnailKey, attempt.Until.Add(media.ValidationTTL)); err != nil {
		return media.Attachment{}, dbError(err)
	}
	a.Status = media.Validating
	return a, dbError(tx.Commit(ctx))
}

func (s *Store) Finish(ctx context.Context, id string, attempt media.Attempt, status string, now time.Time) error {
	changed, err := s.pool.Exec(ctx, `
		UPDATE attachments SET status = $3, avatar_lease_id = NULL, avatar_lease_until = NULL,
		  object_key = CASE WHEN $3 = 'READY' THEN $4 ELSE object_key END,
		  thumbnail_key = CASE WHEN $3 = 'READY' THEN NULLIF($5, '') ELSE thumbnail_key END,
		  completed_at = CASE WHEN $3 = 'READY' THEN $6 ELSE completed_at END,
		  avatar_unlinked_at = CASE WHEN $3 = 'READY' AND purpose = 'AVATAR' THEN $6 ELSE avatar_unlinked_at END
		WHERE id = $1 AND status = 'VALIDATING' AND avatar_lease_id = $2 AND avatar_lease_until > $6`,
		id, attempt.ID, status, attempt.ObjectKey, attempt.ThumbnailKey, now)
	if err != nil {
		return dbError(err)
	}
	if changed.RowsAffected() == 0 {
		return media.ErrState
	}
	return nil
}

func dbError(err error) error {
	if err == nil {
		return nil
	}
	return media.ErrUnavailable
}
