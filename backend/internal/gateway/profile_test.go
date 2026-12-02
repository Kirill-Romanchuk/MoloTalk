package gateway_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoloTeam/MoloTalk/backend/internal/gateway"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/clock"
)

type profileMembership struct {
	owner, contact, unavailable atomic.Bool
	pauseContact                atomic.Bool
	checkReached, resumeCheck   chan struct{}
}

func (c *profileMembership) GetSnapshot(_ context.Context, account string) (gateway.Snapshot, error) {
	if account == "owner" || account == "contact" {
		return gateway.Snapshot{ChatIDs: []string{"shared"}}, nil
	}
	return gateway.Snapshot{}, nil
}

func (c *profileMembership) CheckAccess(ctx context.Context, chatID, account string) (bool, error) {
	if account == "contact" && c.pauseContact.CompareAndSwap(true, false) {
		close(c.checkReached)
		select {
		case <-c.resumeCheck:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	if c.unavailable.Load() {
		return false, errors.New("membership unavailable")
	}
	return chatID == "shared" && ((account == "owner" && c.owner.Load()) ||
		(account == "contact" && c.contact.Load())), nil
}

type profileSessions struct {
	revoked atomic.Bool
}

func (s *profileSessions) CheckSession(_ context.Context, session gateway.Session) (bool, error) {
	return session.ID != "contact" || !s.revoked.Load(), nil
}

func TestAccountEventsRequireActiveSessionAndCurrentSharedChat(t *testing.T) {
	for name, event := range map[string]gateway.Event{
		"profile":  {ProfileOwnerID: "owner", Payload: []byte("profile")},
		"presence": {PresenceUserID: "owner", Payload: []byte("profile")},
	} {
		t.Run(name, func(t *testing.T) { testSharedChatAudience(t, event) })
	}
}

func testSharedChatAudience(t *testing.T, event gateway.Event) {
	clk := clock.NewManual(time.Now())
	chats := &profileMembership{checkReached: make(chan struct{}), resumeCheck: make(chan struct{})}
	auth := new(profileSessions)
	chats.owner.Store(true)
	chats.contact.Store(true)
	module := gateway.New(gateway.Deps{
		Auth: auth, Chats: chats, Clock: clk,
		Verify: func(raw string) (gateway.Session, error) {
			account := raw
			if raw == "owner-other-tab" {
				account = "owner"
			}
			return gateway.Session{ID: raw, AccountID: account, ExpiresAt: clk.Now().Add(time.Minute)}, nil
		},
	}, gateway.DefaultLimits())

	owner, secondTab, contact, outsider := newSocket(), newSocket(), newSocket(), newSocket()
	for i, socket := range []*fakeSocket{owner, secondTab, contact, outsider} {
		go module.Serve(t.Context(), socket)
		token := []string{"owner", "owner-other-tab", "contact", "outsider"}[i]
		socket.in <- gateway.Frame{Identify: &token}
		if expectChannel(t, socket.out).Ready == nil {
			t.Fatal("expected Ready")
		}
	}

	publish := func() {
		module.Publish(event)
		for _, socket := range []*fakeSocket{owner, secondTab} {
			if string(expectChannel(t, socket.out).Event) != "profile" {
				t.Fatal("owner did not receive the profile event")
			}
		}
	}
	expectNoEvent := func(socket *fakeSocket) {
		socket.in <- gateway.Frame{Heartbeat: true}
		if !expectChannel(t, socket.out).HeartbeatAck {
			t.Fatal("profile event reached an unauthorized peer")
		}
	}

	publish()
	if string(expectChannel(t, contact.out).Event) != "profile" {
		t.Fatal("contact did not receive the profile event")
	}
	expectNoEvent(outsider)
	chats.pauseContact.Store(true)
	publish()
	expectChannel(t, chats.checkReached)
	chats.contact.Store(false)
	close(chats.resumeCheck)
	expectNoEvent(contact)
	chats.contact.Store(true)
	chats.owner.Store(false)
	publish()
	expectNoEvent(contact)
	chats.owner.Store(true)
	chats.unavailable.Store(true)
	publish()
	expectNoEvent(contact)
	chats.unavailable.Store(false)
	auth.revoked.Store(true)
	publish()
	if code := expectChannel(t, contact.closed); code != gateway.CloseRevoked {
		t.Fatalf("revoked contact closed with code %d", code)
	}
	expectNoEvent(outsider)
}
