// Package postgres implements the Chat storage ports over PostgreSQL.
package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/MoloTeam/MoloTalk/backend/internal/chat"
)

type Store struct {
	pool *pgxpool.Pool
}

func New(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

var _ chat.DialogRepository = (*Store)(nil)
var _ chat.DialogAccessRepository = (*Store)(nil)

func (s *Store) Check(ctx context.Context) error {
	return s.pool.Ping(ctx)
}

func (s *Store) IsMember(ctx context.Context, actorID, dialogID string) (bool, error) {
	var member bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM channel_members WHERE user_id = $1 AND channel_id = $2)
	`, actorID, dialogID).Scan(&member)
	if err != nil {
		return false, storageError(ctx)
	}
	return member, nil
}

// The caller is already a current member. Authored and deleted messages are excluded from unread.
const readStateJoin = `
	JOIN LATERAL (
		SELECT max(msg.id) FILTER (WHERE receipt.read_at IS NOT NULL) AS read_id,
		       least(count(*) FILTER (WHERE msg.author_id <> $1 AND receipt.read_at IS NULL), 2147483647)::int AS unread
		FROM messages msg
		LEFT JOIN message_receipts receipt ON receipt.message_id = msg.id AND receipt.user_id = $1
		WHERE msg.channel_id = c.id AND msg.deleted_at IS NULL
	) state ON true`

func (s *Store) DialogReadStates(ctx context.Context, actorID string) ([]chat.DialogReadState, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT c.id::text, state.read_id::text, state.unread
		FROM channels c
		JOIN channel_members mine ON mine.channel_id = c.id AND mine.user_id = $1
	`+readStateJoin+`
		ORDER BY c.id`, actorID)
	if err != nil {
		return nil, storageError(ctx)
	}
	defer rows.Close()
	states := make([]chat.DialogReadState, 0)
	for rows.Next() {
		var state chat.DialogReadState
		if err := rows.Scan(&state.ChatID, &state.LastReadMessageID, &state.UnreadCount); err != nil {
			return nil, storageError(ctx)
		}
		states = append(states, state)
	}
	if err := rows.Err(); err != nil {
		return nil, storageError(ctx)
	}
	return states, nil
}

type dialogQueries interface {
	QueryRow(context.Context, string, ...any) pgx.Row
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func (s *Store) FindDirect(ctx context.Context, actorID, peerID string) (chat.Dialog, error) {
	return findDirect(ctx, s.pool, actorID, peerID)
}

func findDirect(ctx context.Context, db dialogQueries, actorID, peerID string) (chat.Dialog, error) {
	var dialogID string
	err := db.QueryRow(ctx, `
		SELECT c.id::text
		FROM channels c
		JOIN channel_members a ON a.channel_id = c.id AND a.user_id = $1
		JOIN channel_members b ON b.channel_id = c.id AND b.user_id = $2
		WHERE c.kind = 'DIRECT'
		  AND NOT EXISTS (
		    SELECT 1 FROM channel_members m
		    WHERE m.channel_id = c.id AND m.user_id NOT IN ($1, $2)
		  )
		ORDER BY c.created_at, c.id
		LIMIT 1`, actorID, peerID).Scan(&dialogID)
	if errors.Is(err, pgx.ErrNoRows) {
		return chat.Dialog{}, chat.ErrDialogNotFound
	}
	if err != nil {
		return chat.Dialog{}, storageError(ctx)
	}
	return getDialog(ctx, db, actorID, dialogID)
}

func (s *Store) CreateDirect(ctx context.Context, input chat.DirectDialogInput) (chat.Dialog, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return chat.Dialog{}, storageError(ctx)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var dialogID string
	err = tx.QueryRow(ctx, `
		INSERT INTO channels (id, created_by_id, kind, direct_pair_key, created_at)
		VALUES ($1, $2, 'DIRECT', $3, $4)
		ON CONFLICT (direct_pair_key) DO NOTHING
		RETURNING id::text`, input.ID, input.ActorID, input.PairKey, input.CreatedAt).Scan(&dialogID)
	if errors.Is(err, pgx.ErrNoRows) {
		// The conflicting insertion has committed. A new statement can see its members.
		return findDirect(ctx, tx, input.ActorID, input.PeerID)
	}
	if err != nil {
		return chat.Dialog{}, createError(ctx, err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO channel_members (channel_id, user_id, role, joined_at)
		VALUES ($1, $2, 'MEMBER', $4), ($1, $3, 'MEMBER', $4)`,
		dialogID, input.ActorID, input.PeerID, input.CreatedAt,
	); err != nil {
		return chat.Dialog{}, createError(ctx, err)
	}

	dialog, err := getDialog(ctx, tx, input.ActorID, dialogID)
	if err != nil {
		return chat.Dialog{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return chat.Dialog{}, storageError(ctx)
	}
	return dialog, nil
}

func (s *Store) GetDialog(ctx context.Context, actorID, dialogID string) (chat.Dialog, error) {
	return getDialog(ctx, s.pool, actorID, dialogID)
}

func getDialog(ctx context.Context, db dialogQueries, actorID, dialogID string) (chat.Dialog, error) {
	dialogs, err := readDialogs(ctx, db, actorID, &dialogID, nil, 1)
	if err != nil {
		return chat.Dialog{}, err
	}
	if len(dialogs) == 0 {
		return chat.Dialog{}, chat.ErrDialogNotFound
	}
	return dialogs[0], nil
}

func (s *Store) ListDialogs(ctx context.Context, actorID string, after *chat.DialogPosition, limit int) ([]chat.Dialog, error) {
	return readDialogs(ctx, s.pool, actorID, nil, after, limit)
}

const dialogRowsQuery = `
	WITH page AS (
		SELECT c.id, c.kind, c.name, c.owner_id, c.closed_at,
		       COALESCE(recent.created_at, c.created_at) AS activity_at, recent.id AS message_id
		FROM channels c
		JOIN channel_members mine ON mine.channel_id = c.id AND mine.user_id = $1
		LEFT JOIN LATERAL (
		  SELECT id, created_at FROM messages
		  WHERE channel_id = c.id AND deleted_at IS NULL
		  ORDER BY created_at DESC, id DESC
		  LIMIT 1
		) recent ON true
		WHERE ($2::ulid IS NULL OR c.id = $2)
		  AND ($3::timestamptz IS NULL OR (COALESCE(recent.created_at, c.created_at), c.id) < ($3, $4::ulid))
		ORDER BY activity_at DESC, c.id DESC
		LIMIT $5
	)
	SELECT c.id::text, c.kind, c.name, c.owner_id::text, c.closed_at, c.activity_at, c.message_id::text, state.unread,
	       u.id::text, u.display_name, u.avatar_attachment_id::text, m.joined_at,
	       CASE WHEN c.owner_id = u.id THEN 'OWNER' ELSE m.role END
	FROM page c
	` + readStateJoin + `
	JOIN channel_members m ON m.channel_id = c.id
	JOIN users u ON u.id = m.user_id
	ORDER BY c.activity_at DESC, c.id DESC, m.user_id`

func readDialogs(
	ctx context.Context,
	db dialogQueries,
	actorID string,
	dialogID *string,
	after *chat.DialogPosition,
	limit int,
) ([]chat.Dialog, error) {
	var afterAt *time.Time
	var afterID *string
	if after != nil {
		afterAt, afterID = &after.ActivityAt, &after.ID
	}
	rows, err := db.Query(ctx, dialogRowsQuery, actorID, dialogID, afterAt, afterID, limit)
	if err != nil {
		return nil, storageError(ctx)
	}
	defer rows.Close()

	dialogs := make([]chat.Dialog, 0)
	for rows.Next() {
		var dialog chat.Dialog
		var member chat.Member
		if err := rows.Scan(&dialog.ID, &dialog.Kind, &dialog.Name, &dialog.OwnerID, &dialog.ClosedAt,
			&dialog.ActivityAt, &dialog.LastMessageID, &dialog.UnreadCount, &member.ID, &member.DisplayName,
			&member.AvatarAttachmentID, &member.JoinedAt, &member.Role); err != nil {
			return nil, storageError(ctx)
		}
		if len(dialogs) == 0 || dialogs[len(dialogs)-1].ID != dialog.ID {
			dialogs = append(dialogs, dialog)
		}
		last := &dialogs[len(dialogs)-1]
		last.Members = append(last.Members, member)
	}
	if err := rows.Err(); err != nil {
		return nil, storageError(ctx)
	}
	return dialogs, nil
}

func createError(ctx context.Context, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23503" {
		return chat.ErrDialogNotFound
	}
	return storageError(ctx)
}

func storageError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return chat.ErrDialogUnavailable
}
