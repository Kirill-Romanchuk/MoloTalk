package auth

import (
	"context"
	"crypto/sha256"
	"errors"
	"time"
)

const (
	MaxLoginFailures   = 5
	LoginAttemptWindow = 15 * time.Minute
)

var ErrLoginLimited = errors.New("auth: login attempt limit reached")

type LoginInput struct {
	Identifier string
	Password   string
}

type LoginCredentials struct {
	Profile      Profile
	PasswordHash string
}

type LoginCredentialsReader interface {
	FindLoginCredentials(ctx context.Context, identifier string) (LoginCredentials, error)
}

type LoginAttemptResult int

const (
	LoginRejected LoginAttemptResult = iota
	LoginAccepted
	LoginLimited
)

// LoginAttemptStore serializes one identifier's attempts. The callback reads
// credentials using the transaction-scoped reader after checking the limit.
// A false result records a failure. A callback error aborts the transaction.
type LoginAttemptStore interface {
	CheckAndRecordAttempt(
		ctx context.Context,
		key [sha256.Size]byte,
		now func() time.Time,
		verify func(context.Context, LoginCredentialsReader) (bool, error),
	) (LoginAttemptResult, error)
}

func (m *Module) Login(ctx context.Context, input LoginInput) (TokenPair, error) {
	identifier, err := NormalizeIdentifier(input.Identifier)
	if err != nil {
		return TokenPair{}, err
	}

	var verified LoginCredentials
	result, err := m.deps.LoginAttempts.CheckAndRecordAttempt(
		ctx, sha256.Sum256([]byte(identifier)), m.deps.Clock.Now,
		func(ctx context.Context, reader LoginCredentialsReader) (bool, error) {
			credentials, err := reader.FindLoginCredentials(ctx, identifier)
			if errors.Is(err, ErrProfileNotFound) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			verified = credentials
			return m.deps.Hasher.Verify(ctx, input.Password, credentials.PasswordHash)
		},
	)
	if err != nil {
		return TokenPair{}, err
	}
	switch result {
	case LoginLimited:
		return TokenPair{}, ErrLoginLimited
	case LoginAccepted:
		session, pair, err := m.prepareSession(ctx, verified.Profile)
		if err != nil {
			return TokenPair{}, err
		}
		if err := m.deps.Sessions.CreateSession(ctx, session, verified.PasswordHash); err != nil {
			return TokenPair{}, err
		}
		return pair, nil
	default:
		return TokenPair{}, ErrUnauthenticated
	}
}

// IntrospectSession checks the current state for an already authorized caller.
func (m *Module) IntrospectSession(ctx context.Context, claims Claims) (bool, error) {
	return m.deps.SessionReader.IsSessionActive(ctx, claims, m.deps.Clock.Now().UTC())
}
