package chat_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/MoloTeam/MoloTalk/backend/internal/chat"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/clock"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/idgen"
)

const (
	alice = "01ARZ3NDEKTSV4RRFFQ69G5FA1"
	bob   = "01ARZ3NDEKTSV4RRFFQ69G5FA2"
	first = "01ARZ3NDEKTSV4RRFFQ69G5FA4"
	last  = "01ARZ3NDEKTSV4RRFFQ69G5FA5"
)

type dialogRepository struct {
	existing  chat.Dialog
	created   chat.DirectDialogInput
	page      []chat.Dialog
	limit     int
	after     *chat.DialogPosition
	listCalls int
}

func (r *dialogRepository) FindDirect(context.Context, string, string) (chat.Dialog, error) {
	if r.existing.ID == "" {
		return chat.Dialog{}, chat.ErrDialogNotFound
	}
	return r.existing, nil
}

func (r *dialogRepository) CreateDirect(_ context.Context, input chat.DirectDialogInput) (chat.Dialog, error) {
	r.created = input
	return chat.Dialog{ID: input.ID}, nil
}

func (r *dialogRepository) GetDialog(context.Context, string, string) (chat.Dialog, error) {
	return r.existing, nil
}

func (r *dialogRepository) ListDialogs(_ context.Context, _ string, after *chat.DialogPosition, limit int) ([]chat.Dialog, error) {
	r.listCalls++
	r.limit, r.after = limit, after
	return r.page, nil
}

func TestDirectDialogCanonicalPairAndRepeat(t *testing.T) {
	t.Parallel()
	repo := &dialogRepository{}
	now := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	ids := idgen.NewSequence(ulid.MustParse(first))
	module := chat.New(chat.Deps{Dialogs: repo, Clock: clock.NewManual(now), IDs: ids})
	if _, err := module.CreateDirectChat(t.Context(), alice, alice); !errors.Is(err, chat.ErrInvalidDialogInput) {
		t.Fatalf("self-dialog: %v", err)
	}
	dialog, err := module.CreateDirectChat(t.Context(), bob, alice)
	if err != nil || dialog.ID != first || repo.created.PairKey != "direct:"+alice+":"+bob || repo.created.CreatedAt != now {
		t.Fatalf("dialog=%+v input=%+v err=%v", dialog, repo.created, err)
	}

	repo.existing = dialog
	repeated, err := module.CreateDirectChat(t.Context(), alice, bob)
	if err != nil || repeated.ID != first || ids.Remaining() != 0 {
		t.Fatalf("repeated=%+v err=%v", repeated, err)
	}
}

func TestDialogCursorIsBoundToUserAndPageSize(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	repo := &dialogRepository{page: []chat.Dialog{{ID: last, ActivityAt: now}, {ID: first, ActivityAt: now}}}
	module := chat.New(chat.Deps{Dialogs: repo, CursorKey: bytes.Repeat([]byte{7}, 32)})
	one, two := 1, 2
	page, err := module.ListChats(t.Context(), alice, &one, "")
	if err != nil || len(page.Dialogs) != 1 || page.NextCursor == "" || repo.limit != 2 {
		t.Fatalf("page=%+v err=%v", page, err)
	}
	for _, request := range []struct {
		actor  string
		limit  *int
		cursor string
	}{
		{bob, &one, page.NextCursor},
		{alice, &two, page.NextCursor},
		{alice, &one, page.NextCursor + "g"},
	} {
		if _, err := module.ListChats(t.Context(), request.actor, request.limit, request.cursor); !errors.Is(err, chat.ErrInvalidDialogInput) {
			t.Fatalf("invalid continuation: %v", err)
		}
	}
	if repo.listCalls != 1 {
		t.Fatalf("invalid requests reached storage: %d", repo.listCalls)
	}
	repo.page = repo.page[1:]
	page, err = module.ListChats(t.Context(), alice, &one, page.NextCursor)
	if err != nil || len(page.Dialogs) != 1 || page.NextCursor != "" || repo.after == nil || repo.after.ID != last {
		t.Fatalf("page=%+v after=%+v err=%v", page, repo.after, err)
	}
}

func TestDialogPageBounds(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		limit      *int
		fetchLimit int
	}{
		{name: "omitted", fetchLimit: 51},
		{name: "minimum", limit: limitPointer(1), fetchLimit: 2},
		{name: "maximum", limit: limitPointer(100), fetchLimit: 101},
		{name: "zero", limit: limitPointer(0)},
		{name: "too large", limit: limitPointer(101)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &dialogRepository{}
			module := chat.New(chat.Deps{Dialogs: repo})
			page, err := module.ListChats(t.Context(), alice, tc.limit, "")
			if tc.fetchLimit == 0 {
				if !errors.Is(err, chat.ErrInvalidDialogInput) || repo.listCalls != 0 {
					t.Fatalf("invalid limit: err=%v listCalls=%d", err, repo.listCalls)
				}
				return
			}
			if err != nil || repo.limit != tc.fetchLimit || page.NextCursor != "" || len(page.Dialogs) != 0 {
				t.Fatalf("page=%+v fetch limit=%d err=%v", page, repo.limit, err)
			}
		})
	}
}

func limitPointer(limit int) *int {
	return &limit
}
