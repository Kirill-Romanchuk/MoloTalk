package presence_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/MoloTeam/MoloTalk/backend/internal/presence"
)

type chats map[string][]string

func (c chats) ChatIDs(_ context.Context, user string) ([]string, error) {
	if user == "failure" {
		return nil, errors.New("chat unavailable")
	}
	return c[user], nil
}

type store struct {
	ids []string
	err error
}

func (*store) Renew(context.Context, presence.Connection) (presence.Transition, error) {
	return presence.Online, nil
}
func (*store) Disconnect(context.Context, presence.Connection) (presence.Transition, error) {
	return presence.Unchanged, nil
}
func (*store) Expire(context.Context, int64) ([]string, error) { return []string{"member"}, nil }
func (s *store) Online(_ context.Context, ids []string) ([]bool, error) {
	s.ids = ids
	out := make([]bool, len(ids))
	for i, id := range ids {
		out[i] = id == "member"
	}
	return out, s.err
}

type publisher struct{ changes []presence.Status }

func (p *publisher) PublishPresence(_ context.Context, s presence.Status) error {
	p.changes = append(p.changes, s)
	return nil
}

func TestGetPresenceFiltersCurrentMembershipAndDeduplicates(t *testing.T) {
	ctx := t.Context()
	memberships := chats{"viewer": {"shared"}, "member": {"shared"}, "outsider": {"other"}}
	s := &store{}
	m := presence.New(presence.Deps{States: s, Chats: memberships})
	requested := []string{"outsider", "member", "viewer", "member", "missing"}
	got, err := m.Get(ctx, "viewer", requested)
	want := []presence.Status{{UserID: "member", Online: true}, {UserID: "viewer"}}
	if err != nil || !reflect.DeepEqual(got, want) || !reflect.DeepEqual(s.ids, []string{"member", "viewer"}) {
		t.Fatalf("got %v, store query %v, error %v", got, s.ids, err)
	}
	delete(memberships, "member")
	got, err = m.Get(ctx, "viewer", requested)
	if err != nil || !reflect.DeepEqual(got, want[1:]) {
		t.Fatalf("after membership removal: %v, %v", got, err)
	}
	if result, err := m.Get(ctx, "viewer", []string{"failure"}); result != nil || !errors.Is(err, presence.ErrUnavailable) {
		t.Fatalf("failed access check: %v, %v", result, err)
	}
	s.err = errors.New("Redis unavailable")
	if result, err := m.Get(ctx, "viewer", requested); result != nil || !errors.Is(err, presence.ErrUnavailable) {
		t.Fatalf("failed Redis read: %v, %v", result, err)
	}
}

func TestPublishOnlyAggregateChanges(t *testing.T) {
	ctx := t.Context()
	events := &publisher{}
	m := presence.New(presence.Deps{States: &store{}, Events: events})
	connection := presence.Connection{UserID: "member"}
	for _, action := range []func() error{
		func() error { return m.Heartbeat(ctx, connection) },
		func() error { return m.Disconnect(ctx, connection) },
		func() error { return m.Expire(ctx) },
	} {
		if err := action(); err != nil {
			t.Fatal(err)
		}
	}
	want := []presence.Status{{UserID: "member", Online: true}, {UserID: "member"}}
	if !reflect.DeepEqual(events.changes, want) {
		t.Fatalf("transitions %v, want %v", events.changes, want)
	}
}
