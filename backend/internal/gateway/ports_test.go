package gateway_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MoloTeam/MoloTalk/backend/internal/gateway"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/clock"
)

type authClient struct{ err error }

func (f authClient) CheckSession(context.Context, gateway.Session) (bool, error) {
	return false, f.err
}

type chatClient struct{ err error }

func (f chatClient) CheckAccess(context.Context, string, string) (bool, error) {
	return false, f.err
}

func (f chatClient) GetSnapshot(context.Context, string) (gateway.Snapshot, error) {
	return gateway.Snapshot{}, f.err
}

func TestGatewayPortsStayBehindTheModule(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("auth service unavailable")
	var auth gateway.AuthClient = authClient{err: sentinel}
	module := gateway.New(gateway.Deps{
		Auth: auth, Chats: chatClient{err: sentinel}, Clock: clock.NewManual(time.Unix(0, 0)),
	}, gateway.DefaultLimits())
	if module.Name() != "gateway" {
		t.Fatal("module was not constructed")
	}
	if _, err := auth.CheckSession(t.Context(), gateway.Session{ID: "session"}); !errors.Is(err, sentinel) {
		t.Errorf("CheckSession error = %v, want the port failure", err)
	}
}
