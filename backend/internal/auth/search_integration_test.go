//go:build integration

package auth_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	molotalkv1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
	"github.com/MoloTeam/MoloTalk/backend/internal/auth"
	"github.com/MoloTeam/MoloTalk/backend/internal/auth/access"
)

func TestSearchUsersPostgres(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	insertUser := func(id, username, name string) {
		t.Helper()
		if _, err := f.pool.Exec(ctx,
			`INSERT INTO users (id, username, email, display_name, created_at) VALUES ($1, $2, $3, $4, $5)`,
			id, username, username+"@example.com", name, f.clock.Now()); err != nil {
			t.Fatalf("insert fixture user %s: %v", id, err)
		}
	}

	const callerID = "00000000000000000000000001"
	const loginID = "00000000000000000000000002"
	const emailID = "00000000000000000000000003"
	const literalID = "00000000000000000000000004"
	insertUser(callerID, "self", "Anna Member")
	insertUser(loginID, "anna", "Anna Switch-Team")
	insertUser(emailID, "other", "Анна Петрова")
	insertUser(literalID, "tool", `Tool C++ 100% a.b p\q`)
	insertUser("00000000000000000000000005", "alternate", "Tool Cxx 1000 axb pq")
	avatarID := setSearchAvatar(t, f, emailID)

	var orderedIDs []string
	for n := 60; n < 115; n++ {
		orderedIDs = append(orderedIDs, fmt.Sprintf("%026d", n))
	}
	for i := len(orderedIDs) - 1; i >= 0; i-- {
		insertUser(orderedIDs[i], "member"+orderedIDs[i], "Group Member")
	}

	for _, tc := range []struct {
		name  string
		query string
		limit int32
		ids   []string
	}{
		{name: "exact login, same name, exclude caller before limit", query: "ANNA", limit: 1, ids: []string{loginID}},
		{name: "deduplicate login and name", query: "anna", limit: 50, ids: []string{loginID}},
		{name: "exact handle", query: "@OTHER", limit: 20, ids: []string{emailID}},
		{name: "private email excluded", query: "OTHER@EXAMPLE.COM", limit: 20},
		{name: "partial email prefix", query: "other@", limit: 20},
		{name: "partial identifier suffix", query: "example.com", limit: 20},
		{name: "partial login", query: "nna", limit: 20},
		{name: "Latin word after hyphen", query: "tEam", limit: 20, ids: []string{loginID}},
		{name: "Cyrillic second word", query: "пЕТ", limit: 20, ids: []string{emailID}},
		{name: "middle of Cyrillic word", query: "етров", limit: 20},
		{name: "literal plus", query: "C++", limit: 20, ids: []string{literalID}},
		{name: "literal percent", query: "100%", limit: 20, ids: []string{literalID}},
		{name: "literal dot", query: "a.b", limit: 20, ids: []string{literalID}},
		{name: "literal backslash", query: `p\q`, limit: 20, ids: []string{literalID}},
		{name: "NUL cannot match PostgreSQL text", query: "Anna\x00", limit: 20},
		{name: "ordered limit 1", query: "member", limit: 1, ids: orderedIDs[:1]},
		{name: "ordered limit 20", query: "member", limit: 20, ids: orderedIDs[:20]},
		{name: "ordered limit 50", query: "member", limit: 50, ids: orderedIDs[:50]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			results, err := f.store.SearchUsers(ctx, callerID, tc.query, tc.limit)
			if err != nil {
				t.Fatalf("SearchUsers: %v", err)
			}
			ids := make([]string, 0, len(results))
			for _, result := range results {
				ids = append(ids, result.ID)
				if result.ID == emailID {
					if result.Username != "other" || result.DisplayName != "Анна Петрова" || result.AvatarAttachmentID == nil || *result.AvatarAttachmentID != avatarID {
						t.Errorf("email fixture projection = %+v", result)
					}
				} else if result.AvatarAttachmentID != nil {
					t.Errorf("unexpected avatar for %s", result.ID)
				}
			}
			if !slices.Equal(ids, tc.ids) {
				t.Errorf("IDs = %v, want %v", ids, tc.ids)
			}
		})
	}
}

func setSearchAvatar(t *testing.T, f *fixture, userID string) string {
	t.Helper()

	const avatarID = "00000000000000000000000200"
	ctx, now := t.Context(), f.clock.Now()
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO attachments
		    (id, uploader_id, purpose, status, object_key, filename, content_type, size_bytes,
		     created_at, upload_expires_at)
		VALUES ($1, $2, 'AVATAR', 'READY', 'avatar.png', 'avatar.png', 'image/png', 12, $3, $3)
	`, avatarID, userID, now); err != nil {
		t.Fatalf("insert fixture avatar: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE users SET avatar_attachment_id = $1 WHERE id = $2`, avatarID, userID); err != nil {
		t.Fatalf("set fixture avatar: %v", err)
	}
	return avatarID
}

func TestSearchUsersThroughPublicTransport(t *testing.T) {
	f := newFixture(t)
	transport := newTransport(t, f)
	register := func(identifier, name string) *molotalkv1.SessionTokens {
		t.Helper()
		payload, err := protojson.Marshal(&molotalkv1.RegisterRequest{
			Identifier: identifier, Email: identifier + "@example.com", DisplayName: name, Password: testPassword,
		})
		if err != nil {
			t.Fatalf("encode Register: %v", err)
		}
		response, body := transport.post(t, "Register", string(payload), "req-search-register", "")
		var result molotalkv1.RegisterResponse
		if err := protojson.Unmarshal(body, &result); response.StatusCode != http.StatusOK ||
			err != nil || result.GetTokens().GetAccessToken() == "" {
			t.Fatalf("Register status = %d, decode error = %v", response.StatusCode, err)
		}
		return result.GetTokens()
	}

	caller := register("caller", "Calling User")
	loginMatch := register("bob", "Robert Smith")
	handleMatch := register("search", "Robert Smith")
	avatarID := setSearchAvatar(t, f, handleMatch.GetUser().GetId())

	response, body := transport.post(t, "SearchUsers", `{"query":"Robert"}`, "req-search-namesakes", caller.GetAccessToken())
	var namesakes molotalkv1.SearchUsersResponse
	if err := protojson.Unmarshal(body, &namesakes); response.StatusCode != http.StatusOK || err != nil {
		t.Fatalf("search for namesakes: HTTP %d, decode error %v", response.StatusCode, err)
	}
	handles := make([]string, 0, len(namesakes.GetUsers()))
	for _, user := range namesakes.GetUsers() {
		handles = append(handles, user.GetUsername())
		if user.GetDisplayName() != "Robert Smith" || user.Identifier != nil {
			t.Fatal("unexpected public fields in search result")
		}
	}
	slices.Sort(handles)
	if !slices.Equal(handles, []string{"bob", "search"}) || strings.Contains(string(body), "@example.com") {
		t.Fatal("search did not distinguish namesakes by public username")
	}

	response, body = transport.post(t, "Login",
		`{"identifier":"caller","password":"`+testPassword+`"}`, "req-search-login", "")
	var loggedIn molotalkv1.LoginResponse
	if err := protojson.Unmarshal(body, &loggedIn); response.StatusCode != http.StatusOK ||
		err != nil || loggedIn.GetTokens().GetAccessToken() == "" {
		t.Fatalf("Login status = %d, decode error = %v", response.StatusCode, err)
	}

	for _, tc := range []struct {
		name   string
		query  string
		bearer string
		user   *molotalkv1.User
		avatar string
	}{
		{name: "login match with register token", query: "BOB", bearer: caller.GetAccessToken(), user: loginMatch.GetUser()},
		{name: "exact handle with login token", query: "@SEARCH", bearer: loggedIn.GetTokens().GetAccessToken(), user: handleMatch.GetUser(), avatar: avatarID},
		{name: "private email excluded", query: "SEARCH@EXAMPLE.COM", bearer: loggedIn.GetTokens().GetAccessToken()},
		{name: "caller excluded", query: "caller", bearer: caller.GetAccessToken()},
		{name: "no match", query: "unknown", bearer: caller.GetAccessToken()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response, body := transport.post(t, "SearchUsers", `{"query":"`+tc.query+`"}`, "req-search-public", tc.bearer)
			var result molotalkv1.SearchUsersResponse
			if err := protojson.Unmarshal(body, &result); response.StatusCode != http.StatusOK || err != nil {
				t.Fatalf("SearchUsers status = %d, decode error = %v", response.StatusCode, err)
			}
			users := result.GetUsers()
			if tc.user == nil {
				if len(users) != 0 {
					t.Errorf("result count = %d, want 0", len(users))
				}
				return
			}
			if len(users) != 1 {
				t.Fatalf("result count = %d, want 1", len(users))
			}
			got := users[0]
			if got.GetId() != tc.user.GetId() || got.GetDisplayName() != tc.user.GetDisplayName() || got.GetUsername() != tc.user.GetUsername() ||
				got.GetAvatarAttachmentId() != tc.avatar || (got.AvatarAttachmentId == nil) != (tc.avatar == "") {
				t.Error("SearchUsers returned a different public profile")
			}
			if got.Identifier != nil {
				t.Error("SearchUsers exposed the identifier field")
			}
		})
	}

	_, foreignKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate unrelated signing key: %v", err)
	}
	foreignCodec := access.NewCodec(foreignKey, f.clock)
	bearer, err := foreignCodec.Issue(t.Context(), auth.Claims{
		AccountID: caller.GetUser().GetId(), SessionID: caller.GetSessionId(),
	})
	if err != nil {
		t.Fatalf("issue test token with unrelated key: %v", err)
	}
	response, body = transport.post(t, "SearchUsers", `{"query":"bob"}`, "req-search-invalid-signature", bearer.Value)
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("SearchUsers with invalid signature status = %d, want 401", response.StatusCode)
	}
	assertTransportCode(t, body, "unauthenticated")
}
