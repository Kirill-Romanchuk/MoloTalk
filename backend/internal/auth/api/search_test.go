package api_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	molotalkv1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
	"github.com/MoloTeam/MoloTalk/backend/internal/auth"
)

func (f *fakeService) SearchUsers(_ context.Context, callerID, query string, limit *int32) ([]auth.SearchResult, error) {
	if f.search == nil {
		return nil, errors.New("unexpected SearchUsers")
	}
	return f.search(callerID, query, limit)
}

func TestSearchUsersTransportAuthorizationAndValidation(t *testing.T) {
	t.Parallel()

	const callerID = "01ARZ3NDEKTSV4RRFFQ69G5FA1"
	const token = "fixture-access"
	zero, one, fifty, fiftyOne := int32(0), int32(1), int32(50), int32(51)
	tests := []struct {
		name   string
		query  string
		limit  *int32
		bearer string
		status int
		code   string
	}{
		{name: "no bearer", query: "ab", status: http.StatusUnauthorized, code: "unauthenticated"},
		{name: "invalid bearer", query: "ab", bearer: "invalid", status: http.StatusUnauthorized, code: "unauthenticated"},
		{name: "one character", query: "я", bearer: token, status: http.StatusBadRequest, code: "invalid_argument"},
		{name: "two characters without limit", query: "яя", bearer: token, status: http.StatusOK},
		{name: "100 characters", query: strings.Repeat("я", 100), bearer: token, status: http.StatusOK},
		{name: "101 characters", query: strings.Repeat("я", 101), bearer: token, status: http.StatusBadRequest, code: "invalid_argument"},
		{name: "explicit zero", query: "ab", limit: &zero, bearer: token, status: http.StatusBadRequest, code: "invalid_argument"},
		{name: "explicit one", query: "ab", limit: &one, bearer: token, status: http.StatusOK},
		{name: "explicit 50", query: "ab", limit: &fifty, bearer: token, status: http.StatusOK},
		{name: "explicit 51", query: "ab", limit: &fiftyOne, bearer: token, status: http.StatusBadRequest, code: "invalid_argument"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var searches atomic.Int32
			server := newServer(t, &fakeService{
				authenticate: func(raw string) (auth.Claims, error) {
					if raw != token {
						return auth.Claims{}, auth.ErrUnauthenticated
					}
					return auth.Claims{AccountID: callerID}, nil
				},
				search: func(id, query string, limit *int32) ([]auth.SearchResult, error) {
					searches.Add(1)
					if id != callerID || query != tc.query {
						t.Errorf("search caller = %q, query = %q", id, query)
					}
					if (limit == nil) != (tc.limit == nil) || (limit != nil && tc.limit != nil && *limit != *tc.limit) {
						t.Error("search received a different limit or presence")
					}
					return nil, nil
				},
			})
			payload, err := protojson.Marshal(&molotalkv1.SearchUsersRequest{Query: tc.query, Limit: tc.limit})
			if err != nil {
				t.Fatalf("encode search request: %v", err)
			}
			headers := map[string]string{}
			if tc.bearer != "" {
				headers["Authorization"] = "Bearer " + tc.bearer
			}
			response, body := post(t, server, "SearchUsers", string(payload), headers)
			if response.StatusCode != tc.status {
				t.Fatalf("HTTP status = %d, want %d (%s)", response.StatusCode, tc.status, body)
			}
			if tc.code != "" {
				assertConnectCode(t, body, tc.code)
				if got := searches.Load(); got != 0 {
					t.Errorf("rejected request searched %d times", got)
				}
				return
			}
			if got := searches.Load(); got != 1 {
				t.Errorf("accepted request searched %d times, want 1", got)
			}
		})
	}
}
