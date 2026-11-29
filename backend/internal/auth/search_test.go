package auth_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/MoloTeam/MoloTalk/backend/internal/auth"
)

type userSearchFunc func(callerID, query string, limit int32) ([]auth.SearchResult, error)

func (search userSearchFunc) SearchUsers(_ context.Context, callerID, query string, limit int32) ([]auth.SearchResult, error) {
	return search(callerID, query, limit)
}

func TestSearchUsersPassesCallerAndEffectiveLimit(t *testing.T) {
	t.Parallel()

	const callerID = "01ARZ3NDEKTSV4RRFFQ69G5FA1"
	const query = "Пет"
	match := auth.SearchResult{ID: "01ARZ3NDEKTSV4RRFFQ69G5FA2", DisplayName: "Анна Петрова"}
	storageError := errors.New("search failed")
	one, fifty := int32(1), int32(50)
	tests := []struct {
		name      string
		requested *int32
		wantLimit int32
		results   []auth.SearchResult
		err       error
	}{
		{name: "default", wantLimit: 20, results: []auth.SearchResult{match}},
		{name: "explicit minimum and no results", requested: &one, wantLimit: 1},
		{name: "explicit maximum", requested: &fifty, wantLimit: 50, results: []auth.SearchResult{match}},
		{name: "storage error", wantLimit: 20, err: storageError},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			search := userSearchFunc(func(gotCallerID, gotQuery string, gotLimit int32) ([]auth.SearchResult, error) {
				calls++
				if gotCallerID != callerID || gotQuery != query || gotLimit != tc.wantLimit {
					t.Errorf("search parameters = (%q, %q, %d), want (%q, %q, %d)",
						gotCallerID, gotQuery, gotLimit, callerID, query, tc.wantLimit)
				}
				return tc.results, tc.err
			})
			module := auth.New(auth.Deps{Search: search})
			results, err := module.SearchUsers(t.Context(), callerID, query, tc.requested)
			if calls != 1 || !errors.Is(err, tc.err) || !slices.Equal(results, tc.results) {
				t.Fatalf("calls = %d, results = %v, error = %v, want one call, %v, %v",
					calls, results, err, tc.results, tc.err)
			}
		})
	}
}
