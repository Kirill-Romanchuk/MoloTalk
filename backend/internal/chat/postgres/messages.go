package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/MoloTeam/MoloTalk/backend/internal/chat"
)

var _ chat.TextRepository = (*Store)(nil)

const messageColumns = `
	m.id::text, m.channel_id::text, m.author_id::text, m.client_message_id::text,
	CASE WHEN m.deleted_at IS NULL THEN m.text ELSE '' END, m.revision, m.created_at,
	m.edited_at, m.deleted_at, u.display_name, u.avatar_attachment_id::text, ` + attachmentColumns

const attachmentColumns = `CASE WHEN m.deleted_at IS NULL THEN ac.metadata ELSE NULL END,
	(m.deleted_at IS NULL AND (ac.state IS NULL OR ac.state = 'LINKED'))`

func messageFields(message *chat.Message) []any {
	return []any{&message.ID, &message.ChatID, &message.Author, &message.ClientID, &message.Body,
		&message.Version, &message.CreatedAt, &message.EditedAt, &message.DeletedAt,
		&message.AuthorProfile.DisplayName, &message.AuthorProfile.AvatarAttachmentID,
		&message.Attachments, &message.AttachmentsLinked}
}

func (s *Store) SaveText(ctx context.Context, input chat.TextInsert) (chat.Message, bool, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return chat.Message{}, false, storageError(ctx)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	closedAt, err := lockSendChannel(ctx, tx, input.ChatID)
	if err != nil {
		return chat.Message{}, false, err
	}
	members, err := lockMembers(ctx, tx, input.ChatID, input.Author)
	if err != nil {
		return chat.Message{}, false, err
	}
	message, hash, err := findMessage(ctx, tx, input)
	if err == nil {
		if hash != input.RequestHash {
			return chat.Message{}, false, chat.ErrMessageConflict
		}
		return message, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return chat.Message{}, false, storageError(ctx)
	}
	if _, err := findCommand(ctx, tx, input); err == nil {
		return chat.Message{}, false, chat.ErrMessageConflict
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return chat.Message{}, false, storageError(ctx)
	}
	if closedAt != nil {
		return chat.Message{}, false, chat.ErrChatClosed
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO messages(id, channel_id, author_id, client_message_id, text, revision, created_at, request_hash)
		VALUES ($1, $2, $3, $4, $5, 1, $6, $7)`,
		input.ID, input.ChatID, input.Author, input.ClientID, input.Body, input.CreatedAt, input.RequestHash)
	if err != nil {
		return chat.Message{}, false, storageError(ctx)
	}
	if err := saveRecipients(ctx, tx, input.ID, members); err != nil {
		return chat.Message{}, false, err
	}
	message, _, err = findMessage(ctx, tx, input)
	if err != nil {
		return chat.Message{}, false, storageError(ctx)
	}
	if err := tx.Commit(ctx); err != nil {
		return chat.Message{}, false, storageError(ctx)
	}
	return message, true, nil
}

func saveRecipients(ctx context.Context, tx pgx.Tx, message string, members []string) error {
	_, err := tx.Exec(ctx, `INSERT INTO message_receipts(message_id, user_id)
		SELECT $1, recipient::ulid FROM unnest($2::text[]) recipient`, message, members)
	if err != nil {
		return storageError(ctx)
	}
	return nil
}

func lockMembers(ctx context.Context, tx pgx.Tx, chatID, authorID string) ([]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT user_id::text FROM channel_members WHERE channel_id = $1 ORDER BY user_id FOR SHARE`, chatID)
	if err != nil {
		return nil, storageError(ctx)
	}
	defer rows.Close()
	var allowed bool
	recipients := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, storageError(ctx)
		}
		if id == authorID {
			allowed = true
		} else {
			recipients = append(recipients, id)
		}
	}
	if rows.Err() != nil {
		return nil, storageError(ctx)
	}
	if !allowed {
		return nil, chat.ErrDialogNotFound
	}
	return recipients, nil
}

func findMessage(ctx context.Context, tx pgx.Tx, input chat.TextInsert) (chat.Message, string, error) {
	var message chat.Message
	var hash string
	var counts []int32
	err := tx.QueryRow(ctx, "SELECT "+messageColumns+", "+authorReceiptCounts("$2")+`, m.request_hash
		FROM messages m JOIN users u ON u.id = m.author_id
		LEFT JOIN chat_attachment_commands ac ON ac.message_id = m.id
		WHERE m.channel_id = $1 AND m.author_id = $2 AND m.client_message_id = $3`,
		input.ChatID, input.Author, input.ClientID).Scan(append(messageFields(&message), &counts, &hash)...)
	message.ReceiptSummary = summaryFromCounts(counts)
	return message, hash, err
}

func (s *Store) ReadMessages(ctx context.Context, position chat.HistoryPosition) ([]chat.Message, error) {
	args := []any{position.ChatID, position.ActorID, position.Limit}
	var predicates strings.Builder
	addBound := func(operator, id string) {
		if id != "" {
			args = append(args, id)
			fmt.Fprintf(&predicates, " AND id %s $%d::ulid", operator, len(args))
		}
	}
	direction, step := "ASC", ">"
	if position.Descending() {
		direction, step = "DESC", "<"
	}
	switch position.Mode {
	case chat.HistoryBefore:
		addBound("<", position.To)
	case chat.HistoryAfter:
		addBound(">", position.From)
	case chat.HistoryRange:
		addBound(">=", position.From)
		addBound("<=", position.To)
	}
	addBound(step, position.Last)

	// The read and membership predicate share one statement snapshot. The
	// left join returns a sentinel for an authorized empty page only.
	query := `SELECT m.id::text, COALESCE(m.channel_id::text,''), COALESCE(m.author_id::text,''),
		COALESCE(m.client_message_id::text,''), CASE WHEN m.deleted_at IS NULL THEN COALESCE(m.text,'') ELSE '' END,
		COALESCE(m.revision,0), COALESCE(m.created_at,'epoch'::timestamptz),
		m.edited_at, m.deleted_at, COALESCE(u.display_name,''), u.avatar_attachment_id::text,` + attachmentColumns + "," + authorReceiptCounts("$2") + `
		FROM channel_members mine
		LEFT JOIN LATERAL (
			SELECT * FROM messages WHERE channel_id = $1` + predicates.String() + `
			ORDER BY id ` + direction + ` LIMIT $3
		) m ON true
		LEFT JOIN users u ON u.id = m.author_id
		LEFT JOIN chat_attachment_commands ac ON ac.message_id = m.id
		WHERE mine.channel_id = $1 AND mine.user_id = $2
		ORDER BY m.id ` + direction
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, storageError(ctx)
	}
	defer rows.Close()

	hasAccess := false
	messages := make([]chat.Message, 0, position.Limit)
	for rows.Next() {
		hasAccess = true
		var message chat.Message
		var id *string
		var counts []int32
		fields := append(messageFields(&message), &counts)
		fields[0] = &id
		if err := rows.Scan(fields...); err != nil {
			return nil, storageError(ctx)
		}
		if id != nil {
			message.ID = *id
			message.ReceiptSummary = summaryFromCounts(counts)
			messages = append(messages, message)
		}
	}
	if rows.Err() != nil {
		return nil, storageError(ctx)
	}
	if !hasAccess {
		return nil, chat.ErrDialogNotFound
	}
	return messages, nil
}
