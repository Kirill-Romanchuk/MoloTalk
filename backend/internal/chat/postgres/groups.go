package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/MoloTeam/MoloTalk/backend/internal/chat"
)

var (
	_ chat.GroupRepository = (*Store)(nil)
	_ chat.GroupUnitOfWork = (*Store)(nil)
)

func (s *Store) CreateGroup(ctx context.Context, input chat.GroupCreation) (chat.Dialog, bool, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return chat.Dialog{}, false, storageError(ctx)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var chatID string
	err = tx.QueryRow(ctx, `
		INSERT INTO channels (id, created_by_id, client_request_id, create_request_hash, kind, name, owner_id, created_at)
		VALUES ($1, $2, $3, $4, 'GROUP', $5, $2, $6)
		ON CONFLICT (created_by_id, client_request_id) DO NOTHING
		RETURNING id::text`, input.ID, input.ActorID, input.RequestID, input.Hash, input.Name, input.CreatedAt).Scan(&chatID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		var savedHash string
		err = tx.QueryRow(ctx, `
			SELECT id::text, create_request_hash FROM channels
			WHERE created_by_id = $1 AND client_request_id = $2`, input.ActorID, input.RequestID).Scan(&chatID, &savedHash)
		if err != nil {
			return chat.Dialog{}, false, storageError(ctx)
		}
		if savedHash != input.Hash {
			return chat.Dialog{}, false, chat.ErrGroupConflict
		}
		dialog, err := getDialog(ctx, tx, input.ActorID, chatID)
		return dialog, false, err
	case err != nil:
		return chat.Dialog{}, false, createError(ctx, err)
	}

	members := append([]string{input.ActorID}, input.MemberIDs...)
	if _, err := tx.Exec(ctx, `
		INSERT INTO channel_members (channel_id, user_id, role, joined_at)
		SELECT $1, user_id::ulid, 'MEMBER', $3 FROM unnest($2::text[]) AS ids(user_id)`,
		chatID, members, input.CreatedAt); err != nil {
		return chat.Dialog{}, false, createError(ctx, err)
	}
	dialog, err := getDialog(ctx, tx, input.ActorID, chatID)
	if err != nil {
		return chat.Dialog{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return chat.Dialog{}, false, storageError(ctx)
	}
	return dialog, true, nil
}

type groupTransaction struct {
	tx     pgx.Tx
	chatID string
}

func (s *Store) WithinGroup(ctx context.Context, chatID string, apply func(chat.GroupTransaction, chat.GroupState) error) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return storageError(ctx)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var group chat.GroupState
	if err := tx.QueryRow(ctx, `
		SELECT kind, coalesce(owner_id::text, ''), closed_at IS NOT NULL
		FROM channels WHERE id = $1 FOR UPDATE`, chatID).Scan(&group.Kind, &group.OwnerID, &group.Closed); err != nil {
		return dialogRowError(ctx, err)
	}
	rows, err := tx.Query(ctx, `
		SELECT user_id::text, role, joined_at FROM channel_members
		WHERE channel_id = $1 ORDER BY user_id`, chatID)
	if err != nil {
		return storageError(ctx)
	}
	group.Members, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (chat.Member, error) {
		var member chat.Member
		err := row.Scan(&member.ID, &member.Role, &member.JoinedAt)
		return member, err
	})
	if err != nil {
		return storageError(ctx)
	}
	if err := apply(groupTransaction{tx: tx, chatID: chatID}, group); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return storageError(ctx)
	}
	return nil
}

func (g groupTransaction) AddMember(ctx context.Context, id string, at time.Time) error {
	_, err := g.tx.Exec(ctx, `
		INSERT INTO channel_members (channel_id, user_id, role, joined_at)
		VALUES ($1, $2, 'MEMBER', $3)`, g.chatID, id, at)
	if err != nil {
		return createError(ctx, err)
	}
	return nil
}

func (g groupTransaction) RemoveMember(ctx context.Context, id string) error {
	_, err := g.tx.Exec(ctx, "DELETE FROM channel_members WHERE channel_id = $1 AND user_id = $2", g.chatID, id)
	if err != nil {
		return storageError(ctx)
	}
	return nil
}

func (g groupTransaction) SetRole(ctx context.Context, id, role string) error {
	_, err := g.tx.Exec(ctx, "UPDATE channel_members SET role = $3 WHERE channel_id = $1 AND user_id = $2", g.chatID, id, role)
	if err != nil {
		return storageError(ctx)
	}
	return nil
}

func (g groupTransaction) SetOwner(ctx context.Context, owner *string, closedAt *time.Time) error {
	_, err := g.tx.Exec(ctx, "UPDATE channels SET owner_id = $2, closed_at = $3 WHERE id = $1", g.chatID, owner, closedAt)
	if err != nil {
		return storageError(ctx)
	}
	return nil
}

func (g groupTransaction) GetDialog(ctx context.Context, actorID string) (chat.Dialog, error) {
	return getDialog(ctx, g.tx, actorID, g.chatID)
}

func dialogRowError(ctx context.Context, err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return chat.ErrDialogNotFound
	}
	return storageError(ctx)
}
