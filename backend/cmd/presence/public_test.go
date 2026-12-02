package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1/molotalkv1connect"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/accesstoken"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/rpc"
	"github.com/MoloTeam/MoloTalk/backend/internal/presence"
)

const testUser = "01ARZ3NDEKTSV4RRFFQ69G5FA1"

type testMembership struct{}

func (testMembership) ChatIDs(context.Context, string) ([]string, error) {
	return []string{"shared"}, nil
}

type unavailableStore struct{ presence.StateStore }

func (unavailableStore) Online(context.Context, []string) ([]bool, error) {
	return nil, errors.New("Redis offline")
}

func TestGetPresenceRejectsInvalidRequestsAndUnavailableState(t *testing.T) {
	module := presence.New(presence.Deps{Chats: testMembership{}, States: unavailableStore{}})
	server := rpc.NewServer()
	molotalkv1connect.RegisterPresenceServiceHandler(server, handlers{
		module: module, verify: func(raw string) (accesstoken.Claims, error) {
			if raw != "fixture" {
				return accesstoken.Claims{}, errors.New("invalid access token")
			}
			return accesstoken.Claims{UserID: testUser}, nil
		},
	})
	mux := http.NewServeMux()
	rpc.Mount(mux, server)
	for _, tc := range []struct {
		name, auth, body string
		want             int
	}{
		{name: "anonymous", body: `{"userIds":["` + testUser + `"]}`, want: http.StatusUnauthorized},
		{name: "empty ids", auth: "Bearer fixture", body: `{"userIds":[]}`, want: http.StatusBadRequest},
		{name: "Redis unavailable", auth: "Bearer fixture", body: `{"userIds":["` + testUser + `"]}`, want: http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, molotalkv1connect.PresenceServiceGetPresenceProcedure, strings.NewReader(tc.body))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Connect-Protocol-Version", "1")
			r.Header.Set("Authorization", tc.auth)
			result := httptest.NewRecorder()
			mux.ServeHTTP(result, r)
			if result.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", result.Code, tc.want, result.Body)
			}
		})
	}
}
