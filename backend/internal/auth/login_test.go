package auth_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"testing"
	"time"

	"github.com/MoloTeam/MoloTalk/backend/internal/auth"
)

type loginStore struct {
	credentials auth.LoginCredentials
	readErr     error
	limited     bool
	key         [sha256.Size]byte
	identifier  string
}

func (s *loginStore) FindLoginCredentials(_ context.Context, identifier string) (auth.LoginCredentials, error) {
	s.identifier = identifier
	return s.credentials, s.readErr
}

func (s *loginStore) CheckAndRecordAttempt(
	ctx context.Context, key [sha256.Size]byte, _ func() time.Time,
	verify func(context.Context, auth.LoginCredentialsReader) (bool, error),
) (auth.LoginAttemptResult, error) {
	s.key = key
	if s.limited {
		return auth.LoginLimited, nil
	}
	valid, err := verify(ctx, s)
	if valid && err == nil {
		return auth.LoginAccepted, nil
	}
	return auth.LoginRejected, err
}

func TestLoginIssuesSessionForExistingAccount(t *testing.T) {
	t.Parallel()

	accounts, sessions, hasher, codec, refresh, deps := dependencies(t)
	hasher.verified = true
	profile := auth.Profile{ID: "01ARZ3NDEKTSV4RRFFQ69G5FA3", Identifier: "alice@example.com"}
	store := &loginStore{credentials: auth.LoginCredentials{Profile: profile, PasswordHash: "encoded-hash"}}
	deps.LoginAttempts = store
	pair, err := auth.New(deps).Login(t.Context(), auth.LoginInput{Identifier: "  alice@example.com ", Password: "legacy"})
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if len(accounts.created) != 0 || len(sessions.created) != 1 {
		t.Fatal("Login must create one session for the existing account")
	}
	session := sessions.created[0]
	if store.identifier != profile.Identifier || store.key != sha256.Sum256([]byte(profile.Identifier)) {
		t.Fatal("credentials and rate window did not use the normalized identifier")
	}
	if hasher.lastVerify != "legacy|encoded-hash" {
		t.Fatal("Login did not check the stored credential")
	}
	if session.AccountID != profile.ID || session.SessionID != pair.SessionID ||
		session.RefreshTokenHash != refresh.hash || !session.ExpiresAt.Equal(fixedTime.Add(auth.SessionTTL)) {
		t.Fatal("session fields did not match the response or configured lifetime")
	}
	if codec.issued != (auth.Claims{AccountID: profile.ID, SessionID: pair.SessionID}) ||
		pair.AccessToken == "" || pair.RefreshToken != refresh.token ||
		!pair.AccessExpiresAt.Equal(fixedTime.Add(auth.AccessTokenTTL)) || !pair.RefreshExpiresAt.Equal(session.ExpiresAt) {
		t.Fatal("Login did not return the issued pair with the expected claims and expiration")
	}
}

func TestLoginRejectsWithoutPublishingTokens(t *testing.T) {
	t.Parallel()

	failure := errors.New("test dependency error")
	for _, tc := range []struct {
		name      string
		known     bool
		limited   bool
		verified  bool
		signError error
		saveError error
		want      error
		wantSaves int
	}{
		{name: "unknown identifier", want: auth.ErrUnauthenticated},
		{name: "wrong password", known: true, want: auth.ErrUnauthenticated},
		{name: "limited", known: true, limited: true, verified: true, want: auth.ErrLoginLimited},
		{name: "signing failed", known: true, verified: true, signError: failure, want: failure},
		{name: "save failed", known: true, verified: true, saveError: failure, want: failure, wantSaves: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, sessions, hasher, codec, _, deps := dependencies(t)
			sessions.err, codec.issueErr, hasher.verified = tc.saveError, tc.signError, tc.verified
			store := &loginStore{limited: tc.limited, credentials: auth.LoginCredentials{
				Profile: auth.Profile{ID: "01ARZ3NDEKTSV4RRFFQ69G5FA3"}, PasswordHash: "encoded-hash",
			}}
			if !tc.known {
				store.readErr = auth.ErrProfileNotFound
			}
			deps.LoginAttempts = store
			pair, err := auth.New(deps).Login(t.Context(), auth.LoginInput{Identifier: "alice", Password: "sample"})
			if !errors.Is(err, tc.want) || pair != (auth.TokenPair{}) || len(sessions.created) != tc.wantSaves {
				t.Fatalf("error = %v, saves = %d, want %v and %d without a token pair", err, len(sessions.created), tc.want, tc.wantSaves)
			}
			if tc.limited && (store.identifier != "" || hasher.lastVerify != "") {
				t.Fatal("limited request checked credentials")
			}
		})
	}
}

type sessionReaderFunc func(context.Context, auth.Claims, time.Time) (bool, error)

func (f sessionReaderFunc) IsSessionActive(ctx context.Context, claims auth.Claims, now time.Time) (bool, error) {
	return f(ctx, claims, now)
}

func TestIntrospectSessionPassesClockAndPropagatesStorageError(t *testing.T) {
	t.Parallel()

	_, _, _, _, _, deps := dependencies(t)
	want := auth.Claims{AccountID: "account", SessionID: "session"}
	deps.SessionReader = sessionReaderFunc(func(_ context.Context, claims auth.Claims, now time.Time) (bool, error) {
		if claims != want || !now.Equal(fixedTime) {
			t.Fatal("session reader did not receive requested claims and clock time")
		}
		return false, auth.ErrStorageUnavailable
	})
	active, err := auth.New(deps).IntrospectSession(t.Context(), want)
	if active || !errors.Is(err, auth.ErrStorageUnavailable) {
		t.Fatalf("IntrospectSession = %v, %v", active, err)
	}
}
