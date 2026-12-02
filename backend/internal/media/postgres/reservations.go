package postgres

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/MoloTeam/MoloTalk/backend/internal/media"
)

func (s *Store) Reserve(ctx context.Context, claim media.Reservation) ([]media.Attachment, error) {
	if len(claim.AttachmentIDs) == 0 || len(claim.AttachmentIDs) > 5 {
		return nil, media.ErrInvalid
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, dbError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `INSERT INTO media_attachment_reservations
		(id, channel_id, author_id, attachment_ids, state) VALUES ($1,$2,$3,$4,'RESERVED')
		ON CONFLICT (id) DO NOTHING`, claim.ID, claim.ChatID, claim.AuthorID, claim.AttachmentIDs); err != nil {
		return nil, dbError(err)
	}
	var state, channel, author string
	var ids []string
	err = tx.QueryRow(ctx, `SELECT state, COALESCE(channel_id::text,''), COALESCE(author_id::text,''),
		attachment_ids FROM media_attachment_reservations WHERE id = $1 FOR UPDATE`, claim.ID).
		Scan(&state, &channel, &author, &ids)
	if err != nil {
		return nil, dbError(err)
	}
	if state == "RELEASED" || channel != claim.ChatID || author != claim.AuthorID || !slices.Equal(ids, claim.AttachmentIDs) {
		return nil, media.ErrState
	}
	rows, err := tx.Query(ctx, `SELECT `+fields+` FROM attachments a
		WHERE a.id = ANY($1::text[]::ulid[]) ORDER BY a.id FOR UPDATE`, claim.AttachmentIDs)
	if err != nil {
		return nil, dbError(err)
	}
	files, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (media.Attachment, error) {
		return scanAttachment(row)
	})
	if err != nil {
		return nil, dbError(err)
	}
	if len(files) != len(claim.AttachmentIDs) {
		return nil, media.ErrState
	}
	index := make(map[string]media.Attachment, len(files))
	for _, file := range files {
		if file.Owner != claim.AuthorID || file.Purpose != media.MessagePurpose || file.Status != media.Ready ||
			(file.ReservationID != "" && file.ReservationID != claim.ID) ||
			(file.ChatID != "" && (file.ChatID != claim.ChatID || file.ReservationID != claim.ID)) {
			return nil, media.ErrState
		}
		index[file.ID] = file
	}
	if state == "RESERVED" {
		if _, err := tx.Exec(ctx, `UPDATE attachments SET message_reservation_id = $1
			WHERE id = ANY($2::text[]::ulid[])`, claim.ID, claim.AttachmentIDs); err != nil {
			return nil, dbError(err)
		}
	}
	for i, id := range claim.AttachmentIDs {
		files[i] = index[id]
	}
	return files, dbError(tx.Commit(ctx))
}

func (s *Store) Resolve(ctx context.Context, id string, confirm bool, now time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return dbError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if !confirm {
		if _, err := tx.Exec(ctx, `INSERT INTO media_attachment_reservations (id, state)
			VALUES ($1,'RELEASED') ON CONFLICT (id) DO NOTHING`, id); err != nil {
			return dbError(err)
		}
	}
	want := "RELEASED"
	if confirm {
		want = "LINKED"
	}
	var state, channel string
	var ids []string
	err = tx.QueryRow(ctx, `SELECT state, COALESCE(channel_id::text,''), attachment_ids
		FROM media_attachment_reservations WHERE id = $1 FOR UPDATE`, id).Scan(&state, &channel, &ids)
	if errors.Is(err, pgx.ErrNoRows) {
		return media.ErrState
	}
	if err != nil {
		return dbError(err)
	}
	if state == want {
		return dbError(tx.Commit(ctx))
	}
	if state != "RESERVED" {
		return media.ErrState
	}
	query, args := `UPDATE attachments SET message_reservation_id = NULL WHERE message_reservation_id = $1`, []any{id}
	if confirm {
		query, args = `UPDATE attachments SET channel_id = $2, linked_at = $3
			WHERE message_reservation_id = $1 AND status = 'READY' AND channel_id IS NULL`, []any{id, channel, now}
	}
	result, err := tx.Exec(ctx, query, args...)
	if err != nil {
		return dbError(err)
	}
	if result.RowsAffected() != int64(len(ids)) {
		return media.ErrState
	}
	if _, err := tx.Exec(ctx, `UPDATE media_attachment_reservations SET state = $2 WHERE id = $1`, id, want); err != nil {
		return dbError(err)
	}
	return dbError(tx.Commit(ctx))
}
