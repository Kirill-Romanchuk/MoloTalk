// Package postgres реализует порты Auth поверх PostgreSQL и pgx.
package postgres

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/MoloTeam/MoloTalk/backend/internal/auth"
)

// Store хранит аккаунты и сеансы Auth.
type Store struct {
	pool *pgxpool.Pool
}

// Open открывает пул и подтверждает доступность PostgreSQL. Ошибки не
// содержат DSN и текст драйвера с параметрами подключения.
func Open(ctx context.Context, dsn string) (*Store, error) {
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("postgres: invalid database url")
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, errors.New("postgres: database unavailable")
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, errors.New("postgres: database unavailable")
	}
	return &Store{pool: pool}, nil
}

// New создаёт хранилище на готовом пуле.
func New(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// Close освобождает пул.
func (s *Store) Close() {
	s.pool.Close()
}

// Check подтверждает готовность PostgreSQL для /readyz.
func (s *Store) Check(ctx context.Context) error {
	return s.pool.Ping(ctx)
}

// CreateWithSession атомарно сохраняет пользователя, учётные данные, сеанс и
// хеш refresh token. Коммит выполняется последним шагом.
func (s *Store) CreateWithSession(ctx context.Context, registration auth.Registration) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return databaseError(ctx, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// A unique violation includes the conflicting value in PostgreSQL's error
	// detail. Handle expected conflicts without emitting an error in PostgreSQL.
	inserted, err := tx.Exec(ctx,
		`INSERT INTO users (id, username, email, display_name, created_at)
		VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING`,
		registration.AccountID, registration.Username, registration.Email, registration.DisplayName, registration.CreatedAt,
	)
	if err != nil {
		return databaseError(ctx, err)
	}
	if inserted.RowsAffected() == 0 {
		return registrationConflict(ctx, tx, registration.Username, registration.Email)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO user_auth (user_id, password_hash, password_changed_at) VALUES ($1, $2, $3)`,
		registration.AccountID, registration.PasswordHash, registration.CreatedAt,
	); err != nil {
		return databaseError(ctx, err)
	}
	if err := insertSession(ctx, tx, auth.SessionCreation{
		AccountID:        registration.AccountID,
		SessionID:        registration.SessionID,
		RefreshTokenHash: registration.RefreshTokenHash,
		CreatedAt:        registration.CreatedAt,
		ExpiresAt:        registration.SessionExpiresAt,
	}); err != nil {
		return databaseError(ctx, err)
	}
	return databaseError(ctx, tx.Commit(ctx))
}

// CreateSession stores the session and its initial refresh hash atomically.
func (s *Store) CreateSession(ctx context.Context, session auth.SessionCreation, verifiedHash string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return databaseError(ctx, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockAccount(ctx, tx, session.AccountID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return auth.ErrUnauthenticated
		}
		return databaseError(ctx, err)
	}
	hash, err := readPasswordHash(ctx, tx.QueryRow(ctx, selectPasswordHash, session.AccountID))
	if err != nil {
		return err
	}
	if hash != verifiedHash {
		return auth.ErrUnauthenticated
	}
	if err := insertSession(ctx, tx, session); err != nil {
		return databaseError(ctx, err)
	}
	return databaseError(ctx, tx.Commit(ctx))
}

func insertSession(ctx context.Context, tx pgx.Tx, session auth.SessionCreation) error {
	if _, err := tx.Exec(ctx,
		`INSERT INTO sessions (id, user_id, created_at, expires_at) VALUES ($1, $2, $3, $4)`,
		session.SessionID, session.AccountID, session.CreatedAt, session.ExpiresAt,
	); err != nil {
		return err
	}
	_, err := tx.Exec(ctx,
		`INSERT INTO refresh_tokens (token_hash, session_id, expires_at) VALUES ($1, $2, $3)`,
		session.RefreshTokenHash, session.SessionID, session.ExpiresAt,
	)
	return err
}

// IsSessionActive tests the owner, expiry and revocation in one query.
func (s *Store) IsSessionActive(ctx context.Context, claims auth.Claims, now time.Time) (bool, error) {
	return readSessionActivity(ctx, s.pool.QueryRow(ctx, selectSessionActivity, claims.SessionID, claims.AccountID, now))
}

const selectSessionActivity = `
	SELECT EXISTS (
		SELECT 1 FROM sessions
		WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL AND expires_at > $3
	)`

func readSessionActivity(ctx context.Context, row pgx.Row) (bool, error) {
	var active bool
	err := row.Scan(&active)
	return active, databaseError(ctx, err)
}

const selectProfile = `SELECT id, username, display_name, avatar_attachment_id FROM users WHERE id = $1`

// Profile читает собственный профиль по идентификатору аккаунта.
func (s *Store) Profile(ctx context.Context, accountID string) (auth.Profile, error) {
	return readProfile(ctx, s.pool.QueryRow(ctx, selectProfile, accountID))
}

func readProfile(ctx context.Context, row pgx.Row) (auth.Profile, error) {
	var profile auth.Profile
	var avatar pgtype.Text
	err := row.Scan(&profile.ID, &profile.Username, &profile.DisplayName, &avatar)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.Profile{}, auth.ErrProfileNotFound
	}
	if err != nil {
		return auth.Profile{}, databaseError(ctx, err)
	}
	if avatar.Valid {
		value := avatar.String
		profile.AvatarAttachmentID = &value
	}
	return profile, nil
}

// RotateRefresh сериализует изменения сеансов блокировкой строки users,
// перечитывает токен и сеанс и атомарно погашает токен, продлевает сеанс и
// сохраняет новый хеш. Погашенный токен действующего сеанса отзывает сеанс.
func (s *Store) RotateRefresh(ctx context.Context, rotation auth.Rotation, issue auth.IssueAccess) (auth.RotationResult, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return auth.RotationResult{}, databaseError(ctx, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	accountID, err := tokenOwner(ctx, tx, rotation.TokenHash)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return auth.RotationResult{Status: auth.RotationRejected}, nil
		}
		return auth.RotationResult{}, databaseError(ctx, err)
	}
	if err := lockAccount(ctx, tx, accountID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return auth.RotationResult{Status: auth.RotationRejected}, nil
		}
		return auth.RotationResult{}, databaseError(ctx, err)
	}

	var (
		sessionID      string
		ownerID        string
		username       string
		displayName    string
		tokenExpires   time.Time
		sessionExpires time.Time
		consumed       pgtype.Timestamptz
		revoked        pgtype.Timestamptz
		avatar         pgtype.Text
	)
	err = tx.QueryRow(ctx, `
		SELECT rt.session_id, rt.expires_at, rt.consumed_at,
		       s.user_id, s.expires_at, s.revoked_at,
		       u.username, u.display_name, u.avatar_attachment_id
		FROM refresh_tokens rt
		JOIN sessions s ON s.id = rt.session_id
		JOIN users u ON u.id = s.user_id
		WHERE rt.token_hash = $1
		FOR UPDATE OF rt, s`, rotation.TokenHash,
	).Scan(&sessionID, &tokenExpires, &consumed,
		&ownerID, &sessionExpires, &revoked,
		&username, &displayName, &avatar)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.RotationResult{Status: auth.RotationRejected}, nil
	}
	if err != nil {
		return auth.RotationResult{}, databaseError(ctx, err)
	}

	if revoked.Valid || !sessionExpires.After(rotation.Now) {
		return auth.RotationResult{Status: auth.RotationRejected}, nil
	}

	if consumed.Valid {
		if _, err := tx.Exec(ctx,
			`UPDATE sessions SET revoked_at = $2 WHERE id = $1 AND revoked_at IS NULL`,
			sessionID, rotation.Now,
		); err != nil {
			return auth.RotationResult{}, databaseError(ctx, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return auth.RotationResult{}, databaseError(ctx, err)
		}
		return auth.RotationResult{Status: auth.RotationReplay}, nil
	}

	if !tokenExpires.After(rotation.Now) {
		return auth.RotationResult{Status: auth.RotationRejected}, nil
	}

	access, err := issue(ctx, auth.Claims{AccountID: ownerID, SessionID: sessionID})
	if err != nil {
		return auth.RotationResult{}, err
	}

	if _, err := tx.Exec(ctx,
		`UPDATE refresh_tokens SET consumed_at = $2 WHERE token_hash = $1 AND consumed_at IS NULL`,
		rotation.TokenHash, rotation.Now,
	); err != nil {
		return auth.RotationResult{}, databaseError(ctx, err)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE sessions SET expires_at = $2 WHERE id = $1`,
		sessionID, rotation.SessionExpiresAt,
	); err != nil {
		return auth.RotationResult{}, databaseError(ctx, err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO refresh_tokens (token_hash, session_id, expires_at) VALUES ($1, $2, $3)`,
		rotation.NewTokenHash, sessionID, rotation.SessionExpiresAt,
	); err != nil {
		return auth.RotationResult{}, databaseError(ctx, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return auth.RotationResult{}, databaseError(ctx, err)
	}

	profile := auth.Profile{
		ID:          ownerID,
		Username:    username,
		DisplayName: displayName,
	}
	if avatar.Valid {
		value := avatar.String
		profile.AvatarAttachmentID = &value
	}

	return auth.RotationResult{
		Status:    auth.RotationSucceeded,
		Profile:   profile,
		SessionID: sessionID,
		Access:    access,
	}, nil
}

// RevokeSessions отзывает текущий сеанс или все сеансы пользователя.
// Блокировка users согласует отзыв с ротацией.
func (s *Store) RevokeSessions(ctx context.Context, request auth.RevokeRequest) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return databaseError(ctx, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockAccount(ctx, tx, request.AccountID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return auth.ErrProfileNotFound
		}
		return databaseError(ctx, err)
	}

	if request.All {
		if _, err := tx.Exec(ctx,
			`UPDATE sessions SET revoked_at = $2 WHERE user_id = $1 AND revoked_at IS NULL`,
			request.AccountID, request.Now,
		); err != nil {
			return databaseError(ctx, err)
		}
	} else {
		if _, err := tx.Exec(ctx,
			`UPDATE sessions SET revoked_at = $3 WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL`,
			request.SessionID, request.AccountID, request.Now,
		); err != nil {
			return databaseError(ctx, err)
		}
	}
	return databaseError(ctx, tx.Commit(ctx))
}

func tokenOwner(ctx context.Context, tx pgx.Tx, tokenHash string) (string, error) {
	var accountID string
	err := tx.QueryRow(ctx, `
		SELECT s.user_id
		FROM refresh_tokens rt
		JOIN sessions s ON s.id = rt.session_id
		WHERE rt.token_hash = $1`, tokenHash,
	).Scan(&accountID)
	return accountID, err
}

func lockAccount(ctx context.Context, tx pgx.Tx, accountID string) error {
	var locked string
	return tx.QueryRow(ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, accountID).Scan(&locked)
}

func registrationConflict(ctx context.Context, tx pgx.Tx, username, email string) error {
	var usernameTaken, emailTaken bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM users WHERE username = $1),
		       EXISTS(SELECT 1 FROM users WHERE email = $2)`, username, email,
	).Scan(&usernameTaken, &emailTaken); err != nil {
		return databaseError(ctx, err)
	}
	switch {
	case usernameTaken:
		return auth.ErrUsernameTaken
	case emailTaken:
		return auth.ErrEmailTaken
	default:
		return auth.ErrStorageUnavailable
	}
}

func databaseError(ctx context.Context, err error) error {
	if err == nil || ctx.Err() != nil {
		return err
	}

	var pgError *pgconn.PgError
	if errors.As(err, &pgError) {
		if strings.HasPrefix(pgError.Code, "08") || pgError.Code == "57P01" || pgError.Code == "57P02" || pgError.Code == "57P03" {
			return auth.ErrStorageUnavailable
		}
		return err
	}

	var connectError *pgconn.ConnectError
	var networkError *net.OpError
	if errors.As(err, &connectError) || errors.As(err, &networkError) || errors.Is(err, pgconn.ErrConnClosed) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		return auth.ErrStorageUnavailable
	}
	return err
}
