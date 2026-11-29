package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/MoloTeam/MoloTalk/backend/internal/auth"
)

// CheckAndRecordAttempt takes the lock even before the first failure has a row.
// Only a credential rejection writes to the counter and commits.
func (s *Store) CheckAndRecordAttempt(
	ctx context.Context,
	key [sha256.Size]byte,
	now func() time.Time,
	verify func(context.Context, auth.LoginCredentialsReader) (bool, error),
) (auth.LoginAttemptResult, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return auth.LoginRejected, databaseError(ctx, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Distinguish the login lock key derivation from other advisory lock uses.
	const loginNamespace = 0x6d6f6c6f61757468
	lockID := int64(binary.BigEndian.Uint64(key[:8]) ^ loginNamespace)
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", lockID); err != nil {
		return auth.LoginRejected, databaseError(ctx, err)
	}

	hash := hex.EncodeToString(key[:])
	var failures int
	var startedAt time.Time
	err = tx.QueryRow(ctx, `
		SELECT failed_count, window_started_at
		FROM login_attempt_windows WHERE identifier_hash = $1 FOR UPDATE`, hash,
	).Scan(&failures, &startedAt)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return auth.LoginRejected, databaseError(ctx, err)
	}
	at := now().UTC().Truncate(time.Microsecond)
	if failures == 0 || !at.Before(startedAt.Add(auth.LoginAttemptWindow)) {
		failures, startedAt = 0, at
	}
	if failures >= auth.MaxLoginFailures {
		return auth.LoginLimited, nil
	}

	accepted, err := verify(ctx, loginCredentialsReader{tx: tx})
	if err != nil {
		return auth.LoginRejected, err
	}
	if accepted {
		return auth.LoginAccepted, nil
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO login_attempt_windows (identifier_hash, failed_count, window_started_at)
		VALUES ($1, $2, $3)
		ON CONFLICT (identifier_hash) DO UPDATE
		SET failed_count = EXCLUDED.failed_count, window_started_at = EXCLUDED.window_started_at`,
		hash, failures+1, startedAt,
	); err != nil {
		return auth.LoginRejected, databaseError(ctx, err)
	}
	return auth.LoginRejected, databaseError(ctx, tx.Commit(ctx))
}

type loginCredentialsReader struct {
	tx pgx.Tx
}

func (r loginCredentialsReader) FindLoginCredentials(ctx context.Context, identifier string) (auth.LoginCredentials, error) {
	var credentials auth.LoginCredentials
	var avatar pgtype.Text
	profile := &credentials.Profile
	err := r.tx.QueryRow(ctx, `
		SELECT u.id, u.username, u.display_name, u.avatar_attachment_id, a.password_hash
		FROM users u JOIN user_auth a ON a.user_id = u.id WHERE u.username = $1 OR u.email = $1`, identifier,
	).Scan(&profile.ID, &profile.Username, &profile.DisplayName, &avatar, &credentials.PasswordHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.LoginCredentials{}, auth.ErrProfileNotFound
	}
	if err != nil {
		return auth.LoginCredentials{}, databaseError(ctx, err)
	}
	if avatar.Valid {
		profile.AvatarAttachmentID = &avatar.String
	}
	return credentials, nil
}

// PruneLoginAttempts removes expired windows in small transactions without
// waiting for transactions that are currently checking the same identifier.
func (s *Store) PruneLoginAttempts(ctx context.Context, now time.Time) error {
	const batchSize = 500
	for {
		result, err := s.pool.Exec(ctx, `
			DELETE FROM login_attempt_windows WHERE identifier_hash IN (
				SELECT identifier_hash FROM login_attempt_windows WHERE window_started_at <= $1
				ORDER BY window_started_at LIMIT $2 FOR UPDATE SKIP LOCKED
			)`, now.UTC().Add(-auth.LoginAttemptWindow), batchSize,
		)
		if err != nil || result.RowsAffected() < batchSize {
			return databaseError(ctx, err)
		}
	}
}
