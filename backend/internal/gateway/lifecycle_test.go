package gateway_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/MoloTeam/MoloTalk/backend/internal/gateway"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/clock"
)

type activeAuth struct{}

func (activeAuth) CheckSession(context.Context, gateway.Session) (bool, error) { return true, nil }

type fakeSocket struct {
	in      chan gateway.Frame
	out     chan gateway.Outbound
	closed  chan int
	blocked chan struct{}
	once    sync.Once
}

func newSocket() *fakeSocket {
	return &fakeSocket{in: make(chan gateway.Frame, 1), out: make(chan gateway.Outbound, 1), closed: make(chan int, 1)}
}

func (s *fakeSocket) Read(ctx context.Context) (gateway.Frame, error) {
	select {
	case frame := <-s.in:
		return frame, nil
	case <-ctx.Done():
		return gateway.Frame{}, ctx.Err()
	}
}

func (s *fakeSocket) Write(ctx context.Context, frame gateway.Outbound) error {
	if s.blocked != nil && len(frame.Event) > 0 {
		s.once.Do(func() { close(s.blocked) })
		<-ctx.Done()
		return ctx.Err()
	}
	select {
	case s.out <- frame:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *fakeSocket) Close(code int) { s.closed <- code }

func expectChannel[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for gateway")
		var zero T
		return zero
	}
}

func TestSlowPeerDoesNotBlockAnotherPeerAndShutdown(t *testing.T) {
	clk := clock.NewManual(time.Now())
	limits := gateway.DefaultLimits()
	limits.QueueSize = 1
	limits.WriteDeadline = 400 * time.Millisecond
	module := gateway.New(gateway.Deps{
		Auth: activeAuth{}, Chats: chatClient{}, Clock: clk,
		Verify: func(raw string) (gateway.Session, error) {
			return gateway.Session{ID: raw, AccountID: "reader", ExpiresAt: clk.Now().Add(time.Minute)}, nil
		},
	}, limits)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fast, slow := newSocket(), newSocket()
	slow.blocked = make(chan struct{})
	go module.Serve(ctx, slow)
	go module.Serve(ctx, fast)
	for _, socket := range []*fakeSocket{fast, slow} {
		token := "session"
		socket.in <- gateway.Frame{Identify: &token}
		if ready := expectChannel(t, socket.out).Ready; ready == nil {
			t.Fatal("expected Ready")
		}
	}
	for _, value := range []string{"one", "two", "three"} {
		module.Publish(gateway.Event{RecipientID: "reader", Payload: []byte(value)})
		if got := string(expectChannel(t, fast.out).Event); got != value {
			t.Fatalf("fast peer received %q, want %q", got, value)
		}
		if value == "one" {
			expectChannel(t, slow.blocked)
		}
	}
	if code := expectChannel(t, slow.closed); code != gateway.CloseRetry {
		t.Fatalf("slow peer closed with code %d", code)
	}
	shutdown, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	if err := module.Shutdown(shutdown); err != nil {
		t.Fatal(err)
	}
	if code := expectChannel(t, fast.closed); code != gateway.CloseGoingAway {
		t.Fatalf("fast peer closed with code %d", code)
	}
}
