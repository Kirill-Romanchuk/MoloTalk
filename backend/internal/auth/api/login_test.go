package api_test

import (
	"net/http"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	molotalkv1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
	"github.com/MoloTeam/MoloTalk/backend/internal/auth"
)

func TestLoginPublicConnectContract(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		identifier string
		want       int
		code       string
		domainErr  error
	}{
		{identifier: "alice", want: http.StatusOK},
		{identifier: "alice@example.com", want: http.StatusOK},
		{identifier: "Alice", want: http.StatusBadRequest, code: "invalid_argument"},
		{identifier: "missing", want: http.StatusUnauthorized, code: "unauthenticated", domainErr: auth.ErrUnauthenticated},
		{identifier: "wrong", want: http.StatusUnauthorized, code: "unauthenticated", domainErr: auth.ErrUnauthenticated},
		{identifier: "limited", want: http.StatusTooManyRequests, code: "resource_exhausted", domainErr: auth.ErrLoginLimited},
	} {
		t.Run(tc.identifier, func(t *testing.T) {
			server := newServer(t, &fakeService{login: func(input auth.LoginInput) (auth.TokenPair, error) {
				if tc.want == http.StatusBadRequest || input.Identifier != tc.identifier || input.Password != "sample" {
					t.Error("Login handler received unexpected input")
				}
				return pair, tc.domainErr
			}})
			response, body := post(t, server, "Login", `{"identifier":"`+tc.identifier+`","password":"sample"}`, nil)
			if response.StatusCode != tc.want {
				t.Fatalf("status = %d, want %d", response.StatusCode, tc.want)
			}
			if tc.code != "" {
				assertConnectCode(t, body, tc.code)
				return
			}
			var login molotalkv1.LoginResponse
			if err := protojson.Unmarshal(body, &login); err != nil {
				t.Fatalf("decode Login: %v", err)
			}
			if login.GetTokens().GetSessionId() != pair.SessionID || login.GetTokens().GetUser().GetId() != pair.Profile.ID {
				t.Fatal("Login did not map the issued session")
			}
		})
	}
}
