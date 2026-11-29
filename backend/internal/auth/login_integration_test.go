//go:build integration

package auth_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MoloTeam/MoloTalk/backend/internal/auth"
)

func loginWindowHash(identifier string) string {
	hash := sha256.Sum256([]byte(identifier))
	return hex.EncodeToString(hash[:])
}

func TestLoginWindowCountsOnlyFailuresAndExpiresOnBoundary(t *testing.T) {
	f := newFixture(t)
	f.register(t, "alice")
	ctx := t.Context()
	valid := auth.LoginInput{Identifier: "alice", Password: testPassword}
	invalid := auth.LoginInput{Identifier: "  alice  ", Password: "wrong-password"}

	for failure := 1; failure <= auth.MaxLoginFailures; failure++ {
		if _, err := f.module.Login(ctx, invalid); !errors.Is(err, auth.ErrUnauthenticated) {
			t.Fatalf("failure %d: %v", failure, err)
		}
		if failure == 2 {
			if _, err := f.module.Login(ctx, valid); err != nil {
				t.Fatalf("successful login below the limit: %v", err)
			}
			f.clock.Advance(time.Minute)
		}
	}
	if got := f.count(t, `SELECT failed_count FROM login_attempt_windows WHERE identifier_hash = $1`, loginWindowHash("alice")); got != auth.MaxLoginFailures {
		t.Fatalf("stored failures = %d, want %d", got, auth.MaxLoginFailures)
	}

	expiry := fixedTime.Add(auth.LoginAttemptWindow)
	f.clock.Set(expiry.Add(-time.Microsecond))
	if _, err := f.module.Login(ctx, valid); !errors.Is(err, auth.ErrLoginLimited) {
		t.Fatalf("one microsecond before expiry: %v", err)
	}
	if _, err := f.module.Login(ctx, auth.LoginInput{Identifier: "other", Password: "wrong-password"}); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Fatalf("separate identifier: %v", err)
	}

	f.clock.Set(expiry)
	if _, err := f.module.Login(ctx, valid); err != nil {
		t.Fatalf("at expiry: %v", err)
	}
	if err := f.store.PruneLoginAttempts(ctx, f.clock.Now()); err != nil {
		t.Fatalf("prune expired windows: %v", err)
	}
	if got := f.count(t, `SELECT count(*) FROM login_attempt_windows WHERE identifier_hash = $1`, loginWindowHash("alice")); got != 0 {
		t.Fatal("expired window was not cleaned up")
	}
	if got := f.count(t, `SELECT failed_count FROM login_attempt_windows WHERE identifier_hash = $1`, loginWindowHash("other")); got != 1 {
		t.Fatal("cleanup changed the active window")
	}
	if _, err := f.module.Login(ctx, invalid); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Fatalf("first failure of next window: %v", err)
	}
	if got := f.count(t, `SELECT failed_count FROM login_attempt_windows WHERE identifier_hash = $1 AND window_started_at = $2`, loginWindowHash("alice"), expiry); got != 1 {
		t.Fatal("new failure did not open a fresh window")
	}
}

func TestConcurrentFirstLoginFailuresPersistOneWindowPerIdentifier(t *testing.T) {
	f := newFixture(t)
	f.register(t, "alice")
	const requests = 10
	type outcome struct {
		identifier string
		err        error
	}
	done := make(chan outcome, requests+1)
	start := make(chan struct{})
	for i := range requests + 1 {
		go func() {
			<-start
			id := "alice"
			if i%2 == 1 {
				id = " alice "
			}
			if i == requests {
				id = "other"
			}
			_, err := f.module.Login(t.Context(), auth.LoginInput{Identifier: id, Password: "wrong-password"})
			done <- outcome{strings.TrimSpace(id), err}
		}()
	}
	close(start)

	var rejected, limited int
	for range requests + 1 {
		result := <-done
		switch {
		case result.identifier == "other":
			if !errors.Is(result.err, auth.ErrUnauthenticated) {
				t.Errorf("independent identifier: %v", result.err)
			}
		case errors.Is(result.err, auth.ErrUnauthenticated):
			rejected++
		case errors.Is(result.err, auth.ErrLoginLimited):
			limited++
		default:
			t.Errorf("unexpected login result: %v", result.err)
		}
	}
	if rejected != auth.MaxLoginFailures || limited != requests-auth.MaxLoginFailures {
		t.Fatalf("rejected = %d, limited = %d", rejected, limited)
	}
	if got := f.count(t, `SELECT failed_count FROM login_attempt_windows WHERE identifier_hash = $1`, loginWindowHash("alice")); got != auth.MaxLoginFailures {
		t.Fatalf("stored failures = %d", got)
	}
	if got := f.count(t, `SELECT failed_count FROM login_attempt_windows WHERE identifier_hash = $1`, loginWindowHash("other")); got != 1 {
		t.Fatalf("stored failures for independent identifier = %d", got)
	}
}

func TestLoginRollsBackSessionWhenRefreshHashInsertFails(t *testing.T) {
	f := newFixture(t)
	pair := f.register(t, "alice")
	if _, err := f.pool.Exec(t.Context(), `ALTER TABLE refresh_tokens ADD CONSTRAINT test_reject_new_hash CHECK (false) NOT VALID`); err != nil {
		t.Fatalf("inject insert failure: %v", err)
	}
	login, err := f.module.Login(t.Context(), auth.LoginInput{Identifier: "alice", Password: testPassword})
	if err == nil || login != (auth.TokenPair{}) {
		t.Fatal("Login published a token pair after refresh insert failed")
	}
	if got := f.count(t, `SELECT count(*) FROM sessions WHERE user_id = $1`, pair.Profile.ID); got != 1 {
		t.Fatalf("stored sessions = %d, want only the original", got)
	}
	if got := f.count(t, `SELECT count(*) FROM login_attempt_windows`); got != 0 {
		t.Fatal("server failure counted as invalid credentials")
	}
}

func TestIntrospectSessionReadsOwnerRotationExpiryAndRevocation(t *testing.T) {
	f := newFixture(t)
	original := f.register(t, "alice")
	other := f.register(t, "bob")
	ctx := t.Context()
	login, err := f.module.Login(ctx, auth.LoginInput{Identifier: "alice", Password: testPassword})
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	claims := auth.Claims{AccountID: login.Profile.ID, SessionID: login.SessionID}
	check := func(label string, queried auth.Claims, want bool) {
		t.Helper()
		active, err := f.module.IntrospectSession(ctx, queried)
		if err != nil || active != want {
			t.Fatalf("%s: active = %v, error = %v, want active = %v", label, active, err, want)
		}
	}
	check("known session", claims, true)
	check("wrong owner", auth.Claims{AccountID: other.Profile.ID, SessionID: claims.SessionID}, false)
	check("unknown session", auth.Claims{AccountID: claims.AccountID, SessionID: other.Profile.ID}, false)

	if err := f.module.Logout(ctx, auth.Claims{AccountID: original.Profile.ID, SessionID: original.SessionID}, false); err != nil {
		t.Fatalf("logout original session: %v", err)
	}
	check("revoked original session", auth.Claims{AccountID: original.Profile.ID, SessionID: original.SessionID}, false)
	check("login remains independent", claims, true)

	f.clock.Set(login.RefreshExpiresAt.Add(-time.Second))
	check("just before expiry", claims, true)
	next, err := f.module.Refresh(ctx, login.RefreshToken)
	if err != nil {
		t.Fatalf("rotate login session: %v", err)
	}
	f.clock.Set(login.RefreshExpiresAt)
	check("after original expiry", claims, true)
	f.clock.Set(next.RefreshExpiresAt)
	check("at rotated expiry", claims, false)
}
