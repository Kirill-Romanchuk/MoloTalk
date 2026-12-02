package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/MoloTeam/MoloTalk/backend/internal/chat"
)

const commandFields = `id::text, channel_id::text, author_id::text, client_message_id::text,
	body, request_hash, attachment_ids, state, COALESCE(rejection, '')`

func scanCommand(row pgx.Row) (chat.AttachmentCommand, error) {
	var command chat.AttachmentCommand
	err := row.Scan(&command.ID, &command.ChatID, &command.Author, &command.ClientID, &command.Body,
		&command.RequestHash, &command.AttachmentIDs, &command.State, &command.Rejection)
	return command, err
}

func lockSendChannel(ctx context.Context, tx pgx.Tx, chatID string) (*time.Time, error) {
	var closedAt *time.Time
	err := tx.QueryRow(ctx, "SELECT closed_at FROM channels WHERE id = $1 FOR UPDATE", chatID).Scan(&closedAt)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, chat.ErrDialogNotFound
	case err != nil:
		return nil, storageError(ctx)
	default:
		return closedAt, nil
	}
}

func findCommand(ctx context.Context, tx pgx.Tx, input chat.TextInsert) (chat.AttachmentCommand, error) {
	return scanCommand(tx.QueryRow(ctx, `SELECT `+commandFields+` FROM chat_attachment_commands
		WHERE channel_id = $1 AND author_id = $2 AND client_message_id = $3`, input.ChatID, input.Author, input.ClientID))
}

func (s *Store) PrepareAttachments(ctx context.Context, input chat.TextInsert, ids []string) (chat.AttachmentCommand, chat.Message, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return chat.AttachmentCommand{}, chat.Message{}, storageError(ctx)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	closedAt, err := lockSendChannel(ctx, tx, input.ChatID)
	if err != nil {
		return chat.AttachmentCommand{}, chat.Message{}, err
	}
	if _, err := lockMembers(ctx, tx, input.ChatID, input.Author); err != nil {
		return chat.AttachmentCommand{}, chat.Message{}, err
	}
	command, err := findCommand(ctx, tx, input)
	if err == nil {
		if command.RequestHash != input.RequestHash {
			return chat.AttachmentCommand{}, chat.Message{}, chat.ErrMessageConflict
		}
		if command.State == chat.CommandLinked || command.State == chat.CommandAccepted {
			message, _, err := findMessage(ctx, tx, input)
			if err != nil {
				return chat.AttachmentCommand{}, chat.Message{}, storageError(ctx)
			}
			return command, message, nil
		}
		return command, chat.Message{}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return chat.AttachmentCommand{}, chat.Message{}, storageError(ctx)
	}
	_, _, err = findMessage(ctx, tx, input)
	if err == nil {
		return chat.AttachmentCommand{}, chat.Message{}, chat.ErrMessageConflict
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return chat.AttachmentCommand{}, chat.Message{}, storageError(ctx)
	}
	if closedAt != nil {
		return chat.AttachmentCommand{}, chat.Message{}, chat.ErrChatClosed
	}
	_, err = tx.Exec(ctx, `INSERT INTO chat_attachment_commands
		(id, channel_id, author_id, client_message_id, body, request_hash, attachment_ids, state, next_attempt_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,'PREPARED',$8)`, input.ID, input.ChatID, input.Author, input.ClientID,
		input.Body, input.RequestHash, ids, input.CreatedAt.Add(5*time.Second))
	if err != nil {
		return chat.AttachmentCommand{}, chat.Message{}, storageError(ctx)
	}
	if err := tx.Commit(ctx); err != nil {
		return chat.AttachmentCommand{}, chat.Message{}, storageError(ctx)
	}
	return chat.AttachmentCommand{TextInsert: input, AttachmentIDs: ids, State: chat.CommandPrepared}, chat.Message{}, nil
}

func (s *Store) AcceptAttachments(ctx context.Context, command chat.AttachmentCommand, files []chat.MessageAttachment, now time.Time) (chat.Message, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return chat.Message{}, false, storageError(ctx)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	closedAt, err := lockSendChannel(ctx, tx, command.ChatID)
	if err != nil {
		return chat.Message{}, false, err
	}
	recipients, err := lockMembers(ctx, tx, command.ChatID, command.Author)
	if err != nil {
		return chat.Message{}, false, err
	}
	var state string
	if err := tx.QueryRow(ctx, `SELECT state FROM chat_attachment_commands WHERE id = $1 FOR UPDATE`, command.ID).Scan(&state); err != nil {
		return chat.Message{}, false, storageError(ctx)
	}
	switch state {
	case chat.CommandAccepted, chat.CommandLinked:
		message, _, err := findMessage(ctx, tx, command.TextInsert)
		if err != nil {
			return chat.Message{}, false, storageError(ctx)
		}
		return message, false, nil
	case chat.CommandRejected, chat.CommandReleased:
		return chat.Message{}, false, chat.ErrAttachmentsPending
	}
	if closedAt != nil {
		return chat.Message{}, false, chat.ErrChatClosed
	}
	_, err = tx.Exec(ctx, `INSERT INTO messages
		(id, channel_id, author_id, client_message_id, text, attachment_ids, revision, created_at, request_hash)
		VALUES ($1,$2,$3,$4,$5,$6,1,$7,$8)`, command.ID, command.ChatID, command.Author,
		command.ClientID, command.Body, command.AttachmentIDs, now, command.RequestHash)
	if err != nil {
		return chat.Message{}, false, storageError(ctx)
	}
	if err := saveRecipients(ctx, tx, command.ID, recipients); err != nil {
		return chat.Message{}, false, err
	}
	_, err = tx.Exec(ctx, `UPDATE chat_attachment_commands SET state = 'ACCEPTED',
		message_id = id, metadata = $2::jsonb, next_attempt_at = $3, attempt_count = 0 WHERE id = $1`,
		command.ID, files, now.Add(5*time.Second))
	if err != nil {
		return chat.Message{}, false, storageError(ctx)
	}
	message, _, err := findMessage(ctx, tx, command.TextInsert)
	if err != nil {
		return chat.Message{}, false, storageError(ctx)
	}
	if err := tx.Commit(ctx); err != nil {
		return chat.Message{}, false, storageError(ctx)
	}
	return message, true, nil
}

func (s *Store) RejectAttachments(ctx context.Context, id, rejection string, now time.Time) (bool, error) {
	result, err := s.pool.Exec(ctx, `UPDATE chat_attachment_commands SET state = 'REJECTED',
		rejection = $2, next_attempt_at = $3, attempt_count = 0 WHERE id = $1 AND state = 'PREPARED'`, id, rejection, now.Add(5*time.Second))
	if err != nil {
		return false, storageError(ctx)
	}
	return result.RowsAffected() == 1, nil
}

func (s *Store) CompleteAttachments(ctx context.Context, id string, confirm bool) error {
	from, to := chat.CommandRejected, chat.CommandReleased
	if confirm {
		from, to = chat.CommandAccepted, chat.CommandLinked
	}
	_, err := s.pool.Exec(ctx, `UPDATE chat_attachment_commands SET state = $2 WHERE id = $1 AND state = $3`, id, to, from)
	if err != nil {
		return storageError(ctx)
	}
	return nil
}

func (s *Store) ClaimAttachmentCommands(ctx context.Context, now time.Time) ([]chat.AttachmentCommand, error) {
	rows, err := s.pool.Query(ctx, `UPDATE chat_attachment_commands
		SET next_attempt_at = $1::timestamptz + make_interval(secs => (5 * (1 << attempt_count))), attempt_count = LEAST(attempt_count + 1, 5)
		WHERE id IN (SELECT id FROM chat_attachment_commands WHERE next_attempt_at <= $1
		AND state IN ('PREPARED','ACCEPTED','REJECTED')
		ORDER BY next_attempt_at, id FOR UPDATE SKIP LOCKED LIMIT 10)
		RETURNING `+commandFields, now)
	if err != nil {
		return nil, storageError(ctx)
	}
	commands, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (chat.AttachmentCommand, error) {
		return scanCommand(row)
	})
	if err != nil {
		return nil, storageError(ctx)
	}
	return commands, nil
}

func (s *Store) AllowsLinkedAttachment(ctx context.Context, actor, channel, attachment string) (bool, error) {
	var allowed bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM channel_members member
		JOIN messages m ON m.channel_id = member.channel_id
		JOIN chat_attachment_commands c ON c.message_id = m.id AND c.state = 'LINKED'
		WHERE member.user_id = $1 AND member.channel_id = $2 AND m.deleted_at IS NULL
		  AND m.attachment_ids @> ARRAY[$3::varchar(26)]
	)`, actor, channel, attachment).Scan(&allowed)
	if err != nil {
		return false, storageError(ctx)
	}
	return allowed, nil
}
