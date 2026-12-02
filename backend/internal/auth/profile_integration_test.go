//go:build integration

package auth_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	v1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
	"github.com/MoloTeam/MoloTalk/backend/internal/auth"
)

const newPassword = "NewSecret2!"

func passwordChange(next string) auth.PasswordInput {
	return auth.PasswordInput{Current: testPassword, New: next, Confirmation: next}
}

func claimsOf(pair auth.TokenPair) auth.Claims {
	return auth.Claims{AccountID: pair.Profile.ID, SessionID: pair.SessionID}
}

func TestUpdateProfileTransportAndPersistence(t *testing.T) {
	f := newFixture(t)
	owner, other := f.register(t, "alice"), f.register(t, "bob")
	avatar := setSearchAvatar(t, f, owner.Profile.ID)
	transport := newTransport(t, f)
	for _, tc := range []struct {
		name, payload, token, code string
		status                     int
	}{
		{"anonymous", `{"displayName":"Updated"}`, "", "unauthenticated", http.StatusUnauthorized},
		{"wrong token", `{"displayName":"Updated"}`, "invalid", "unauthenticated", http.StatusUnauthorized},
		{"empty", `{"displayName":""}`, owner.AccessToken, "invalid_argument", http.StatusBadRequest},
		{"spaces", `{"displayName":"   "}`, owner.AccessToken, "invalid_argument", http.StatusBadRequest},
		{"too long", `{"displayName":"` + strings.Repeat("а", 65) + `"}`, owner.AccessToken, "invalid_argument", http.StatusBadRequest},
		{"missing avatar with name", `{"displayName":"Updated","avatarAttachmentId":"00000000000000000000000999"}`, owner.AccessToken, "failed_precondition", http.StatusBadRequest},
		{"avatar conflict", `{"avatarAttachmentId":"` + avatar + `","clearAvatar":true}`, owner.AccessToken, "invalid_argument", http.StatusBadRequest},
		{"omitted", `{}`, owner.AccessToken, "", http.StatusOK},
		{"unchanged", `{"displayName":"Alice"}`, owner.AccessToken, "", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response, body := transport.post(t, "UpdateProfile", tc.payload, "profile-invalid", tc.token)
			if response.StatusCode != tc.status {
				t.Fatalf("UpdateProfile status = %d, want %d: %s", response.StatusCode, tc.status, body)
			}
			if tc.code != "" {
				assertTransportCode(t, body, tc.code)
			}
			if result, err := f.store.Profile(t.Context(), owner.Profile.ID); err != nil || result.DisplayName != "Alice" ||
				result.AvatarAttachmentID == nil || *result.AvatarAttachmentID != avatar {
				t.Fatalf("profile changed on a rejected or empty patch: %+v, %v", result, err)
			}
		})
	}
	const updatedName = "Анна Петрова"
	response, body := transport.post(t, "UpdateProfile", `{"displayName":"Анна Петрова","clearAvatar":false}`, "profile-update", owner.AccessToken)
	var updated v1.UpdateProfileResponse
	if err := protojson.Unmarshal(body, &updated); response.StatusCode != http.StatusOK || err != nil {
		t.Fatalf("UpdateProfile: HTTP %d, %v: %s", response.StatusCode, err, body)
	}
	user := updated.GetUser()
	if user.GetId() != owner.Profile.ID || user.GetUsername() != "alice" || user.GetDisplayName() != updatedName ||
		user.GetAvatarAttachmentId() != avatar || strings.Contains(string(body), "alice@example.com") {
		t.Fatalf("incorrect own profile projection: %v", user)
	}
	response, body = transport.post(t, "GetMe", `{}`, "profile-get", owner.AccessToken)
	var own v1.GetMeResponse
	if err := protojson.Unmarshal(body, &own); response.StatusCode != http.StatusOK || err != nil || own.GetUser().GetDisplayName() != updatedName {
		t.Fatalf("GetMe did not return saved name: HTTP %d, %v", response.StatusCode, err)
	}
	results, err := f.module.SearchUsers(t.Context(), other.Profile.ID, "Петрова", nil)
	if err != nil || len(results) != 1 || results[0].ID != owner.Profile.ID || results[0].DisplayName != updatedName {
		t.Fatalf("SearchUsers after profile update = %+v, %v", results, err)
	}
	if profile, err := f.store.Profile(t.Context(), other.Profile.ID); err != nil || profile.DisplayName != "Alice" {
		t.Fatalf("UpdateProfile changed another account: %+v, %v", profile, err)
	}
	response, body = transport.post(t, "UpdateProfile", `{"avatarAttachmentId":"`+avatar+`"}`, "profile-foreign-avatar", other.AccessToken)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("foreign avatar was not rejected: HTTP %d", response.StatusCode)
	}
	assertTransportCode(t, body, "failed_precondition")
	response, body = transport.post(t, "UpdateProfile", `{"clearAvatar":true}`, "profile-clear", owner.AccessToken)
	updated.Reset()
	if err := protojson.Unmarshal(body, &updated); response.StatusCode != http.StatusOK || err != nil ||
		updated.GetUser().AvatarAttachmentId != nil || updated.GetUser().GetDisplayName() != updatedName {
		t.Fatalf("clear did not preserve name: HTTP %d, %v", response.StatusCode, err)
	}
	response, body = transport.post(t, "UpdateProfile", `{"avatarAttachmentId":"`+avatar+`"}`, "profile-set", owner.AccessToken)
	updated.Reset()
	if err := protojson.Unmarshal(body, &updated); response.StatusCode != http.StatusOK || err != nil ||
		updated.GetUser().GetAvatarAttachmentId() != avatar {
		t.Fatalf("own READY avatar was not restored: HTTP %d, %v", response.StatusCode, err)
	}
}

func TestChangePasswordTransportAndSessionIsolation(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	current := f.register(t, "alice")
	secondary := loginForProfileTest(t, f, "alice", testPassword)
	other := f.register(t, "bob")
	transport := newTransport(t, f)
	oldHash, err := f.store.PasswordHash(ctx, current.Profile.ID)
	if err != nil {
		t.Fatal(err)
	}

	changePayload := func(current, next, confirm string) string {
		return `{"currentPassword":"` + current + `","newPassword":"` + next + `","newPasswordConfirmation":"` + confirm + `"}`
	}
	for _, tc := range []struct{ name, old, next, confirm, message string }{
		{"incorrect current", "WrongPass1!", newPassword, newPassword, "current_password"},
		{"same password", testPassword, testPassword, testPassword, "new_password"},
		{"confirmation mismatch", testPassword, newPassword, "Confirmation3!", "new_password_confirmation"},
		{"policy", testPassword, "nopolicy", "nopolicy", "F_Pwd_3"},
		{"character policy", testPassword, "Wrong1!я", "Wrong1!я", "F_Pwd_2"},
		{"missing digit", testPassword, "NoDigit!", "NoDigit!", "F_Pwd_3"},
		{"missing lowercase", testPassword, "NOLOWER1!", "NOLOWER1!", "F_Pwd_3"},
		{"missing uppercase", testPassword, "noupper1!", "noupper1!", "F_Pwd_3"},
		{"missing symbol", testPassword, "NoSymbol1", "NoSymbol1", "F_Pwd_3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response, body := transport.post(t, "ChangePassword", changePayload(tc.old, tc.next, tc.confirm), "password-rejected", current.AccessToken)
			if response.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), tc.message) {
				t.Fatalf("ChangePassword status = %d, expected safe field error", response.StatusCode)
			}
			assertTransportCode(t, body, "invalid_argument")
			for _, value := range []string{tc.old, tc.next, tc.confirm, oldHash} {
				if strings.Contains(string(body), value) || strings.Contains(transport.logs.String(), value) {
					t.Fatal("password or hash leaked")
				}
			}
			if hash, err := f.store.PasswordHash(ctx, current.Profile.ID); err != nil || hash != oldHash {
				t.Fatal("password hash changed on rejection")
			}
			requireProfileSession(t, f, secondary, true)
		})
	}
	response, body := transport.post(t, "ChangePassword", changePayload(testPassword, newPassword, newPassword), "password-no-bearer", "")
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous password change status = %d", response.StatusCode)
	}
	assertTransportCode(t, body, "unauthenticated")

	f.clock.Advance(time.Minute)
	response, body = transport.post(t, "ChangePassword", changePayload(testPassword, newPassword, newPassword), "password-change", current.AccessToken)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("ChangePassword status = %d: %s", response.StatusCode, body)
	}
	var hash string
	var changedAt time.Time
	if err := f.pool.QueryRow(ctx, `SELECT password_hash, password_changed_at FROM user_auth WHERE user_id = $1`, current.Profile.ID).
		Scan(&hash, &changedAt); err != nil || hash == oldHash || hash == newPassword || !changedAt.Equal(f.clock.Now()) {
		t.Fatal("new password hash and timestamp were not saved")
	}
	assertOldProfilePasswordRejected(t, f)
	loginForProfileTest(t, f, "alice", newPassword)
	requireProfileSession(t, f, current, true)
	requireProfileSession(t, f, secondary, false)
	requireProfileSession(t, f, other, true)
	if _, err := f.module.Refresh(ctx, current.RefreshToken); err != nil {
		t.Fatalf("current session did not refresh: %v", err)
	}
	if _, err := f.module.Refresh(ctx, secondary.RefreshToken); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Fatalf("revoked session refreshed: %v", err)
	}
	if _, err := f.module.Refresh(ctx, other.RefreshToken); err != nil {
		t.Fatalf("unrelated account could not refresh: %v", err)
	}
	for _, candidate := range []auth.Claims{
		claimsOf(secondary),
		{AccountID: current.Profile.ID, SessionID: other.SessionID},
		{AccountID: current.Profile.ID, SessionID: "01ARZ3NDEKTSV4RRFFQ69G5FA1"},
	} {
		if err := f.module.ChangePassword(ctx, candidate, auth.PasswordInput{Current: newPassword, New: "Another3!", Confirmation: "Another3!"}); !errors.Is(err, auth.ErrUnauthenticated) {
			t.Fatalf("invalid session was allowed to change a password: %v", err)
		}
	}
	if _, err := f.pool.Exec(ctx, `UPDATE sessions SET expires_at = $2 WHERE id = $1`, current.SessionID, f.clock.Now()); err != nil {
		t.Fatal(err)
	}
	response, body = transport.post(t, "ChangePassword", changePayload(newPassword, "Another3!", "Another3!"), "password-expired-session", current.AccessToken)
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("password change with expired session status = %d", response.StatusCode)
	}
	assertTransportCode(t, body, "unauthenticated")

	f.clock.Advance(auth.AccessTokenTTL)
	for method, payload := range map[string]string{
		"UpdateProfile":  `{"displayName":"Expired JWT"}`,
		"ChangePassword": changePayload(newPassword, "Another3!", "Another3!"),
	} {
		response, body := transport.post(t, method, payload, "profile-expired-bearer", current.AccessToken)
		if response.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s with expired JWT status = %d", method, response.StatusCode)
		}
		assertTransportCode(t, body, "unauthenticated")
	}
}

func loginForProfileTest(t *testing.T, f *fixture, id, password string) auth.TokenPair {
	t.Helper()
	pair, err := f.module.Login(t.Context(), auth.LoginInput{Identifier: id, Password: password})
	if err != nil {
		t.Fatalf("Login failed: %v", err)
	}
	return pair
}

func requireProfileSession(t *testing.T, f *fixture, pair auth.TokenPair, want bool) {
	t.Helper()
	if active, err := f.module.IntrospectSession(t.Context(), claimsOf(pair)); err != nil || active != want {
		t.Fatalf("session active = %v, want %v: %v", active, want, err)
	}
}

func assertOldProfilePasswordRejected(t *testing.T, f *fixture) {
	t.Helper()
	if _, err := f.module.Login(t.Context(), auth.LoginInput{Identifier: "alice", Password: testPassword}); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Fatalf("old password was not rejected: %v", err)
	}
}

type pausedLoginStore struct {
	auth.SessionRepository
	verified    chan<- string
	resume      <-chan struct{}
	afterCommit bool
}

func (s pausedLoginStore) CreateSession(ctx context.Context, session auth.SessionCreation, verifiedHash string) error {
	if s.afterCommit {
		if err := s.SessionRepository.CreateSession(ctx, session, verifiedHash); err != nil {
			return err
		}
	}
	s.verified <- verifiedHash
	select {
	case <-s.resume:
	case <-ctx.Done():
		return ctx.Err()
	}
	if s.afterCommit {
		return nil
	}
	return s.SessionRepository.CreateSession(ctx, session, verifiedHash)
}

func TestLoginAndChangePasswordRace(t *testing.T) {
	t.Run("password change commits first", func(t *testing.T) {
		f := newFixture(t)
		current := f.register(t, "alice")
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		verified, resume := make(chan string, 1), make(chan struct{})
		deps := f.deps
		deps.Sessions = pausedLoginStore{SessionRepository: f.store, verified: verified, resume: resume}
		done := make(chan error, 1)
		go func() {
			pair, err := auth.New(deps).Login(ctx, auth.LoginInput{Identifier: "alice", Password: testPassword})
			if pair.AccessToken != "" || pair.RefreshToken != "" {
				err = errors.New("Login returned tokens for the previous hash")
			}
			done <- err
		}()
		select {
		case checkedHash := <-verified:
			oldHash, err := f.store.PasswordHash(ctx, current.Profile.ID)
			if err != nil || checkedHash != oldHash {
				t.Fatal("Login did not reach session creation with the original verified hash")
			}
		case err := <-done:
			t.Fatalf("Login returned before reaching the write barrier: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if err := f.module.ChangePassword(ctx, claimsOf(current), passwordChange(newPassword)); err != nil {
			t.Fatalf("ChangePassword: %v", err)
		}
		close(resume)
		select {
		case err := <-done:
			if !errors.Is(err, auth.ErrUnauthenticated) {
				t.Fatalf("racing Login error = %v", err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if f.count(t, `SELECT count(*) FROM sessions`) != 1 || f.count(t, `SELECT count(*) FROM refresh_tokens`) != 1 {
			t.Fatal("rejected Login persisted part of a session")
		}
		requireProfileSession(t, f, current, true)
	})

	t.Run("login commits first", func(t *testing.T) {
		f := newFixture(t)
		current := f.register(t, "alice")
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		committed, resume := make(chan string, 1), make(chan struct{})
		deps := f.deps
		deps.Sessions = pausedLoginStore{SessionRepository: f.store, verified: committed, resume: resume, afterCommit: true}
		type result struct {
			pair auth.TokenPair
			err  error
		}
		done := make(chan result, 1)
		go func() {
			pair, err := auth.New(deps).Login(ctx, auth.LoginInput{Identifier: "alice", Password: testPassword})
			done <- result{pair, err}
		}()
		select {
		case <-committed:
		case result := <-done:
			t.Fatalf("Login returned before committing a session: %v", result.err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if f.count(t, `SELECT count(*) FROM sessions WHERE revoked_at IS NULL`) != 2 {
			t.Fatal("Login did not commit an active session before the password change")
		}
		if err := f.module.ChangePassword(ctx, claimsOf(current), passwordChange(newPassword)); err != nil {
			t.Fatalf("ChangePassword: %v", err)
		}
		close(resume)
		var signedIn auth.TokenPair
		select {
		case result := <-done:
			if result.err != nil {
				t.Fatalf("committed Login returned an error: %v", result.err)
			}
			signedIn = result.pair
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		requireProfileSession(t, f, signedIn, false)
		requireProfileSession(t, f, current, true)
		assertOldProfilePasswordRejected(t, f)
		if _, err := f.module.Authenticate(t.Context(), signedIn.AccessToken); err != nil {
			t.Fatalf("local JWT validation changed before exp: %v", err)
		}
	})
}

func failProfileWrite(t *testing.T, f *fixture, operation string) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), `
		CREATE FUNCTION fail_profile_write() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			RAISE EXCEPTION 'injected write failure';
		END; $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), "CREATE TRIGGER injected_failure BEFORE "+operation+
		" FOR EACH ROW EXECUTE FUNCTION fail_profile_write()"); err != nil {
		t.Fatal(err)
	}
}

func TestChangePasswordRollsBackWithSessionRevocation(t *testing.T) {
	f := newFixture(t)
	current := f.register(t, "alice")
	secondary := loginForProfileTest(t, f, "alice", testPassword)
	ctx := t.Context()
	var originalHash string
	var originalChangedAt time.Time
	query := `SELECT password_hash, password_changed_at FROM user_auth WHERE user_id = $1`
	if err := f.pool.QueryRow(ctx, query, current.Profile.ID).Scan(&originalHash, &originalChangedAt); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(time.Minute)
	failProfileWrite(t, f, "UPDATE OF revoked_at ON sessions")
	if err := f.module.ChangePassword(ctx, claimsOf(current), passwordChange(newPassword)); err == nil {
		t.Fatal("password change succeeded despite failed revocation")
	}
	var hash string
	var changedAt time.Time
	if err := f.pool.QueryRow(ctx, query, current.Profile.ID).Scan(&hash, &changedAt); err != nil ||
		hash != originalHash || !changedAt.Equal(originalChangedAt) {
		t.Fatal("hash or password timestamp changed despite rollback")
	}
	requireProfileSession(t, f, current, true)
	requireProfileSession(t, f, secondary, true)
}

type pausedProfileHasher struct {
	auth.PasswordHasher
	reached chan<- struct{}
	resume  <-chan struct{}
}

func (h pausedProfileHasher) Hash(ctx context.Context, plain string) (string, error) {
	h.reached <- struct{}{}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-h.resume:
		return h.PasswordHasher.Hash(ctx, plain)
	}
}

func TestConcurrentChangesCannotBothUsePreviousPassword(t *testing.T) {
	f := newFixture(t)
	current := f.register(t, "alice")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	reached, resume := make(chan struct{}, 2), make(chan struct{})
	deps := f.deps
	deps.Hasher = pausedProfileHasher{PasswordHasher: deps.Hasher, reached: reached, resume: resume}
	module := auth.New(deps)
	type result struct {
		password string
		err      error
	}
	done := make(chan result, 2)
	for _, password := range []string{newPassword, "Alternate7!"} {
		go func() {
			done <- result{password, module.ChangePassword(ctx, claimsOf(current), passwordChange(password))}
		}()
	}
	for range 2 {
		select {
		case <-reached:
		case result := <-done:
			t.Fatalf("password change returned before the barrier: %v", result.err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	close(resume)
	var winner string
	var rejected int
	for range 2 {
		select {
		case result := <-done:
			switch {
			case result.err == nil:
				winner = result.password
			case errors.Is(result.err, auth.ErrInvalidCurrentPassword):
				rejected++
			default:
				t.Fatalf("unexpected error: %v", result.err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if winner == "" || rejected != 1 {
		t.Fatal("expected exactly one accepted password change")
	}
	loginForProfileTest(t, f, "alice", winner)
}

func TestRefreshCannotEscapeConcurrentPasswordChange(t *testing.T) {
	f := newFixture(t)
	current := f.register(t, "alice")
	secondary := loginForProfileTest(t, f, "alice", testPassword)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	start := make(chan struct{})
	changeDone := make(chan error, 1)
	type result struct {
		pair auth.TokenPair
		err  error
	}
	refreshDone := make(chan result, 1)
	go func() {
		<-start
		changeDone <- f.module.ChangePassword(ctx, claimsOf(current), passwordChange(newPassword))
	}()
	go func() {
		<-start
		pair, err := f.module.Refresh(ctx, secondary.RefreshToken)
		refreshDone <- result{pair, err}
	}()
	close(start)
	if err := <-changeDone; err != nil {
		t.Fatalf("ChangePassword: %v", err)
	}
	refreshed := <-refreshDone
	if refreshed.err == nil {
		if _, err := f.module.Refresh(ctx, refreshed.pair.RefreshToken); !errors.Is(err, auth.ErrUnauthenticated) {
			t.Fatalf("rotated token survived revocation: %v", err)
		}
	} else if !errors.Is(refreshed.err, auth.ErrUnauthenticated) {
		t.Fatalf("unexpected concurrent refresh error: %v", refreshed.err)
	}
	requireProfileSession(t, f, secondary, false)
	requireProfileSession(t, f, current, true)
}

type profilePublisherFunc func(context.Context, auth.ProfileChange)

func (f profilePublisherFunc) PublishProfile(ctx context.Context, change auth.ProfileChange) {
	f(ctx, change)
}

func TestProfilePublicationOnlyAfterCommittedNameChange(t *testing.T) {
	f := newFixture(t)
	owner := f.register(t, "alice")
	avatar := setSearchAvatar(t, f, owner.Profile.ID)
	deps := f.deps
	var changes []auth.ProfileChange
	deps.ProfileEvents = profilePublisherFunc(func(ctx context.Context, change auth.ProfileChange) {
		saved, err := f.store.Profile(ctx, owner.Profile.ID)
		if err != nil || saved.DisplayName != change.Profile.DisplayName ||
			(saved.AvatarAttachmentID == nil) != (change.Profile.AvatarAttachmentID == nil) {
			t.Fatalf("name was not committed when publish started: %v", err)
		}
		changes = append(changes, change)
	})
	module := auth.New(deps)
	name := strings.Repeat("а", 64)
	if _, err := module.UpdateProfile(t.Context(), claimsOf(owner), auth.ProfilePatch{DisplayName: &name}); err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 || changes[0].ID == "" || changes[0].Profile.ID != owner.Profile.ID ||
		changes[0].Profile.DisplayName != name || changes[0].Profile.AvatarAttachmentID == nil ||
		*changes[0].Profile.AvatarAttachmentID != avatar || !changes[0].At.Equal(f.clock.Now()) {
		t.Fatal("expected exactly one publication for the committed profile")
	}
	if _, err := module.UpdateProfile(t.Context(), claimsOf(owner), auth.ProfilePatch{ClearAvatar: true}); err != nil ||
		len(changes) != 2 || changes[1].Profile.AvatarAttachmentID != nil {
		t.Fatalf("clear must publish exactly one committed ProfileChanged: %v", err)
	}
	for _, patch := range []auth.ProfilePatch{{}, {DisplayName: &name}, {ClearAvatar: true}} {
		if _, err := module.UpdateProfile(t.Context(), claimsOf(owner), patch); err != nil {
			t.Fatal(err)
		}
	}
	failProfileWrite(t, f, "UPDATE OF display_name ON users")
	rejected := "Not saved"
	if _, err := module.UpdateProfile(t.Context(), claimsOf(owner), auth.ProfilePatch{DisplayName: &rejected}); err == nil {
		t.Fatal("name update did not fail at the database")
	}
	if len(changes) != 2 {
		t.Fatalf("expected no publication on no-op and rollback, got %d total", len(changes))
	}
}

func TestChangePasswordUsesExistingLengthBounds(t *testing.T) {
	f := newFixture(t)
	owner := f.register(t, "alice")
	for _, invalid := range []string{"Ab1!x", "Ab1!" + strings.Repeat("x", 61)} {
		if err := f.module.ChangePassword(t.Context(), claimsOf(owner), passwordChange(invalid)); err == nil ||
			!strings.Contains(err.Error(), "F_Pwd_1") {
			t.Fatalf("wrong length did not produce F_Pwd_1: %v", err)
		}
	}
	current := testPassword
	for _, valid := range []string{"Ab1!xx", "Ab1!" + strings.Repeat("x", 60)} {
		if err := f.module.ChangePassword(t.Context(), claimsOf(owner),
			auth.PasswordInput{Current: current, New: valid, Confirmation: valid}); err != nil {
			t.Fatalf("accepted boundary was rejected: %v", err)
		}
		current = valid
	}
	loginForProfileTest(t, f, "alice", current)
}
