package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/MoloTeam/MoloTalk/backend/internal/auth"
)

const selectPasswordHash = `SELECT password_hash FROM user_auth WHERE user_id = $1`

func (s *Store) UpdateDisplayName(ctx context.Context, accountID, name string) (auth.Profile, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return auth.Profile{}, false, databaseError(ctx, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	profile, err := readProfile(ctx, tx.QueryRow(ctx, selectProfile+` FOR UPDATE`, accountID))
	if err != nil {
		return auth.Profile{}, false, err
	}
	if profile.DisplayName == name {
		return profile, false, nil
	}
	if _, err := tx.Exec(ctx, `UPDATE users SET display_name = $2 WHERE id = $1`, accountID, name); err != nil {
		return auth.Profile{}, false, databaseError(ctx, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return auth.Profile{}, false, databaseError(ctx, err)
	}
	profile.DisplayName = name
	return profile, true, nil
}

func (s *Store) PasswordHash(ctx context.Context, accountID string) (string, error) {
	return readPasswordHash(ctx, s.pool.QueryRow(ctx, selectPasswordHash, accountID))
}

func readPasswordHash(ctx context.Context, row pgx.Row) (string, error) {
	var hash string
	err := row.Scan(&hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", auth.ErrUnauthenticated
	}
	return hash, databaseError(ctx, err)
}

func (s *Store) ChangePassword(ctx context.Context, claims auth.Claims, oldHash, newHash string, now func() time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return databaseError(ctx, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockAccount(ctx, tx, claims.AccountID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return auth.ErrUnauthenticated
		}
		return databaseError(ctx, err)
	}
	at := now().UTC()
	active, err := readSessionActivity(ctx, tx.QueryRow(ctx, selectSessionActivity, claims.SessionID, claims.AccountID, at))
	if err != nil {
		return err
	}
	if !active {
		return auth.ErrUnauthenticated
	}
	changed, err := tx.Exec(ctx, `
		UPDATE user_auth SET password_hash = $3, password_changed_at = $4
		WHERE user_id = $1 AND password_hash = $2`, claims.AccountID, oldHash, newHash, at)
	if err != nil {
		return databaseError(ctx, err)
	}
	if changed.RowsAffected() == 0 {
		return auth.ErrInvalidCurrentPassword
	}
	if _, err := tx.Exec(ctx, `
		UPDATE sessions SET revoked_at = $3
		WHERE user_id = $1 AND id <> $2 AND revoked_at IS NULL`, claims.AccountID, claims.SessionID, at); err != nil {
		return databaseError(ctx, err)
	}
	return databaseError(ctx, tx.Commit(ctx))
}
