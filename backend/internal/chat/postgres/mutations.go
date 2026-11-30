package postgres

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/MoloTeam/MoloTalk/backend/internal/chat"
)

func (s *Store) EditText(ctx context.Context, edit chat.TextEdit) (chat.Message, bool, error) {
	return s.changeMessage(ctx, edit.MessageTarget, func(tx pgx.Tx, message *chat.Message) (bool, error) {
		if message.DeletedAt != nil {
			return false, chat.ErrMessageDeleted
		}
		if message.Version != int(edit.ExpectedRevision) {
			return false, chat.ErrMessageRevision
		}
		if edit.Text == nil {
			return false, nil
		}
		text := *edit.Text
		if text == "" {
			var linked bool
			err := tx.QueryRow(ctx, `
				SELECT EXISTS (
					SELECT 1 FROM messages m
					JOIN attachments a ON a.id::text = ANY(m.attachment_ids)
					WHERE m.id = $1 AND a.channel_id = m.channel_id AND a.linked_at IS NOT NULL
					AND a.status = 'READY' AND a.purpose = 'MESSAGE_ATTACHMENT'
				)`, message.ID).Scan(&linked)
			if err != nil {
				return false, storageError(ctx)
			}
			if !linked {
				return false, chat.ErrInvalidMessageInput
			}
		}
		if text == message.Body {
			return false, nil
		}
		if message.Version == math.MaxInt32 {
			return false, chat.ErrRevisionLimit
		}
		err := tx.QueryRow(ctx, `
			UPDATE messages SET text = $3, edited_at = $4, revision = revision + 1
			WHERE id = $1 AND revision = $2 AND deleted_at IS NULL RETURNING revision, edited_at`,
			message.ID, message.Version, text, edit.At).Scan(&message.Version, &message.EditedAt)
		if err != nil {
			return false, storageError(ctx)
		}
		message.Body = text
		return true, nil
	})
}

func (s *Store) DeleteText(ctx context.Context, target chat.MessageTarget, at time.Time) (chat.Message, bool, error) {
	return s.changeMessage(ctx, target, func(tx pgx.Tx, message *chat.Message) (bool, error) {
		if message.DeletedAt != nil {
			return false, nil
		}
		if message.Version == math.MaxInt32 {
			return false, chat.ErrRevisionLimit
		}
		err := tx.QueryRow(ctx, `
			UPDATE messages SET deleted_at = $2, revision = revision + 1
			WHERE id = $1 RETURNING revision, deleted_at`, message.ID, at).
			Scan(&message.Version, &message.DeletedAt)
		if err != nil {
			return false, storageError(ctx)
		}
		message.Body = ""
		return true, nil
	})
}

func (s *Store) changeMessage(ctx context.Context, target chat.MessageTarget,
	apply func(pgx.Tx, *chat.Message) (bool, error),
) (chat.Message, bool, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return chat.Message{}, false, storageError(ctx)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockChatMember(ctx, tx, target.ChatID, target.ActorID); err != nil {
		return chat.Message{}, false, err
	}
	var message chat.Message
	var counts []int32
	fields := append(messageFields(&message), &counts)
	err = tx.QueryRow(ctx, "SELECT "+messageColumns+", "+authorReceiptCounts("$3")+`
		FROM messages m JOIN users u ON u.id = m.author_id
		WHERE m.channel_id = $1 AND m.id = $2 FOR UPDATE OF m`,
		target.ChatID, target.MessageID, target.ActorID).Scan(fields...)
	if err != nil {
		return chat.Message{}, false, messageAccessError(ctx, err)
	}
	if message.Author != target.ActorID {
		return chat.Message{}, false, chat.ErrMessageAuthor
	}
	changed, err := apply(tx, &message)
	if err != nil {
		return chat.Message{}, false, err
	}
	if changed {
		if err := tx.Commit(ctx); err != nil {
			return chat.Message{}, false, storageError(ctx)
		}
	}
	if message.DeletedAt == nil {
		message.ReceiptSummary = summaryFromCounts(counts)
	}
	return message, changed, nil
}

// Membership mutations and message writes use the same channel-first lock order.
func lockChatMember(ctx context.Context, tx pgx.Tx, chatID, actorID string) error {
	var present int
	if err := tx.QueryRow(ctx, "SELECT 1 FROM channels WHERE id = $1 FOR UPDATE", chatID).Scan(&present); err != nil {
		return messageAccessError(ctx, err)
	}
	if err := tx.QueryRow(ctx, `
		SELECT 1 FROM channel_members WHERE channel_id = $1 AND user_id = $2 FOR SHARE`, chatID, actorID).Scan(&present); err != nil {
		return messageAccessError(ctx, err)
	}
	return nil
}

func messageAccessError(ctx context.Context, err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return chat.ErrDialogNotFound
	}
	return storageError(ctx)
}
