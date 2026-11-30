package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/MoloTeam/MoloTalk/backend/internal/chat"
)

var _ chat.ReceiptRepository = (*Store)(nil)

const countReceipts = `count(*)::int, count(r.delivered_at)::int, count(r.read_at)::int`

func authorReceiptCounts(actor string) string {
	return `CASE WHEN m.author_id = ` + actor + ` AND m.deleted_at IS NULL
		THEN (SELECT ARRAY[` + countReceipts + `] FROM message_receipts r WHERE r.message_id = m.id) END`
}

func summaryFromCounts(counts []int32) *chat.ReceiptSummary {
	if len(counts) != 3 {
		return nil
	}
	return &chat.ReceiptSummary{Recipients: counts[0], Delivered: counts[1], Read: counts[2]}
}

func (s *Store) UpsertMonotonic(ctx context.Context, ack chat.Acknowledgement) (chat.AckResult, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return chat.AckResult{}, storageError(ctx)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockChatMember(ctx, tx, ack.ChatID, ack.ActorID); err != nil {
		return chat.AckResult{}, err
	}

	changes, err := applyAcknowledgement(ctx, tx, ack)
	if err != nil {
		return chat.AckResult{}, err
	}
	if err := loadSummaries(ctx, tx, changes); err != nil {
		return chat.AckResult{}, err
	}
	result := chat.AckResult{Changes: changes}
	if ack.Read {
		if err := tx.QueryRow(ctx, readStatesSelect+" WHERE c.id = $2", ack.ActorID, ack.ChatID).
			Scan(&result.State.ChatID, &result.State.LastReadMessageID, &result.State.UnreadCount); err != nil {
			return chat.AckResult{}, storageError(ctx)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return chat.AckResult{}, storageError(ctx)
	}
	return result, nil
}

func applyAcknowledgement(ctx context.Context, tx pgx.Tx, ack chat.Acknowledgement) ([]chat.ReceiptChange, error) {
	rows, err := tx.Query(ctx, `
		WITH eligible AS (
			SELECT m.id, m.author_id
			FROM messages m
			JOIN message_receipts mine ON mine.message_id = m.id AND mine.user_id = $2
			WHERE m.channel_id = $1 AND m.id = ANY($3::text[]::ulid[])
		), changed AS (
			UPDATE message_receipts r
			SET delivered_at = coalesce(r.delivered_at, $5::timestamptz),
			    read_at = CASE WHEN $4 THEN coalesce(r.read_at, greatest(r.delivered_at, $5::timestamptz)) ELSE r.read_at END
			FROM eligible e
			WHERE r.message_id = e.id AND r.user_id = $2
			  AND (r.delivered_at IS NULL OR ($4 AND r.read_at IS NULL))
			RETURNING r.message_id, r.delivered_at, r.read_at
		)
		SELECT e.id::text, e.author_id::text, c.delivered_at, c.read_at
		FROM eligible e LEFT JOIN changed c ON c.message_id = e.id
		ORDER BY e.id`, ack.ChatID, ack.ActorID, ack.MessageIDs, ack.Read, ack.At)
	if err != nil {
		return nil, storageError(ctx)
	}
	defer rows.Close()
	matched := false
	var changes []chat.ReceiptChange
	for rows.Next() {
		matched = true
		change := chat.ReceiptChange{Receipt: chat.Receipt{AccountID: ack.ActorID}}
		r := &change.Receipt
		if err := rows.Scan(&r.MessageID, &change.AuthorID, &r.DeliveredAt, &r.ReadAt); err != nil {
			return nil, storageError(ctx)
		}
		if r.DeliveredAt != nil {
			changes = append(changes, change)
		}
	}
	if rows.Err() != nil {
		return nil, storageError(ctx)
	}
	if !matched {
		return nil, chat.ErrNoReceipts
	}
	return changes, nil
}

func loadSummaries(ctx context.Context, tx pgx.Tx, changes []chat.ReceiptChange) error {
	if len(changes) == 0 {
		return nil
	}
	ids := make([]string, 0, len(changes))
	byID := make(map[string]*chat.ReceiptSummary, len(changes))
	for i := range changes {
		id := changes[i].Receipt.MessageID
		ids = append(ids, id)
		byID[id] = &changes[i].Summary
	}
	rows, err := tx.Query(ctx, "SELECT r.message_id::text, "+countReceipts+`
		FROM message_receipts r WHERE r.message_id = ANY($1::text[]::ulid[]) GROUP BY r.message_id`, ids)
	if err != nil {
		return storageError(ctx)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var summary chat.ReceiptSummary
		if err := rows.Scan(&id, &summary.Recipients, &summary.Delivered, &summary.Read); err != nil {
			return storageError(ctx)
		}
		*byID[id] = summary
	}
	if rows.Err() != nil {
		return storageError(ctx)
	}
	return nil
}

func (s *Store) GetSummary(ctx context.Context, target chat.MessageTarget) (chat.ReceiptDetails, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT m.author_id::text, r.user_id::text, r.delivered_at, r.read_at
		FROM channel_members mine
		JOIN messages m ON m.channel_id = mine.channel_id AND m.id = $3
		LEFT JOIN message_receipts r ON r.message_id = m.id AND m.author_id = mine.user_id
		WHERE mine.channel_id = $1 AND mine.user_id = $2
		ORDER BY r.user_id`, target.ChatID, target.ActorID, target.MessageID)
	if err != nil {
		return chat.ReceiptDetails{}, storageError(ctx)
	}
	defer rows.Close()
	result := chat.ReceiptDetails{Receipts: make([]chat.Receipt, 0)}
	found := false
	for rows.Next() {
		found = true
		var author string
		var recipient *string
		r := chat.Receipt{MessageID: target.MessageID}
		if err := rows.Scan(&author, &recipient, &r.DeliveredAt, &r.ReadAt); err != nil {
			return chat.ReceiptDetails{}, storageError(ctx)
		}
		if author != target.ActorID {
			return chat.ReceiptDetails{}, chat.ErrMessageAuthor
		}
		if recipient == nil {
			continue
		}
		r.AccountID = *recipient
		result.Receipts = append(result.Receipts, r)
		result.Summary.Recipients++
		if r.DeliveredAt != nil {
			result.Summary.Delivered++
		}
		if r.ReadAt != nil {
			result.Summary.Read++
		}
	}
	if rows.Err() != nil {
		return chat.ReceiptDetails{}, storageError(ctx)
	}
	if !found {
		return chat.ReceiptDetails{}, chat.ErrDialogNotFound
	}
	return result, nil
}
