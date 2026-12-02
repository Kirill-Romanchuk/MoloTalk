package gateway_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MoloTeam/MoloTalk/backend/internal/gateway"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/clock"
)

type presenceCall struct {
	session    string
	connection string
	disconnect bool
}

type presenceCalls chan presenceCall

func (c presenceCalls) Renew(_ context.Context, s gateway.Session, id string) error {
	c <- presenceCall{session: s.ID, connection: id}
	return nil
}
func (c presenceCalls) Disconnect(_ context.Context, s gateway.Session, id string) error {
	c <- presenceCall{session: s.ID, connection: id, disconnect: true}
	return nil
}

type pingSocket struct {
	*fakeSocket
	ping   chan error
	probes chan struct{}
}

func (s *pingSocket) Ping(ctx context.Context) error {
	select {
	case s.probes <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case result := <-s.ping:
		return result
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestTwoGatewaysRenewOnlyConfirmedConnections(t *testing.T) {
	calls := make(presenceCalls, 10)
	makePeer := func() (*pingSocket, chan time.Time, context.CancelFunc) {
		clk := clock.NewManual(time.Now())
		steps := make(chan time.Time, 8)
		idle := make(chan time.Time)
		m := gateway.New(gateway.Deps{
			Clock: clk, Auth: activeAuth{}, Chats: chatClient{}, Presence: calls,
			Tick: func(period time.Duration) (<-chan time.Time, func()) {
				if period == 4*time.Second {
					return steps, func() {}
				}
				return idle, func() {}
			},
			Verify: func(string) (gateway.Session, error) {
				return gateway.Session{ID: "session", AccountID: "reader", ExpiresAt: clk.Now().Add(time.Minute)}, nil
			},
		}, gateway.DefaultLimits())
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		s := &pingSocket{fakeSocket: newSocket(), ping: make(chan error, 1), probes: make(chan struct{}, 1)}
		go m.Serve(ctx, s)
		raw := "token"
		s.in <- gateway.Frame{Identify: &raw}
		if expectChannel(t, s.out).Ready == nil {
			t.Fatal("missing Ready")
		}
		return s, steps, cancel
	}
	a, aSteps, stopA := makePeer()
	b, bSteps, stopB := makePeer()
	probe := func(s *pingSocket, steps chan time.Time, result error) {
		steps <- time.Now()
		expectChannel(t, s.probes)
		s.ping <- result
	}
	probe(a, aSteps, errors.New("no pong"))
	probe(a, aSteps, nil)
	first := expectChannel(t, calls)
	probe(b, bSteps, nil)
	second := expectChannel(t, calls)
	if first.disconnect || second.disconnect || first.session != "session" || second.session != "session" ||
		first.connection == "" || first.connection == second.connection {
		t.Fatalf("unexpected renewals: %v %v", first, second)
	}
	stopA()
	if got := expectChannel(t, calls); !got.disconnect || got.connection != first.connection {
		t.Fatalf("disconnected the wrong connection: %v", got)
	}
	probe(b, bSteps, nil)
	if got := expectChannel(t, calls); got != second {
		t.Fatalf("remaining connection changed: %v", got)
	}
	stopB()
	if got := expectChannel(t, calls); !got.disconnect || got.connection != second.connection {
		t.Fatalf("missing final disconnect: %v", got)
	}
}
