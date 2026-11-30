package transport_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"google.golang.org/protobuf/proto"

	v1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
	"github.com/MoloTeam/MoloTalk/backend/internal/gateway"
	"github.com/MoloTeam/MoloTalk/backend/internal/gateway/transport"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/clock"
)

const (
	alice  = "01ARZ3NDEKTSV4RRFFQ69G5FA1"
	bob    = "01ARZ3NDEKTSV4RRFFQ69G5FA2"
	chat   = "01ARZ3NDEKTSV4RRFFQ69G5FA3"
	origin = "https://example.test"
)

type authPort struct{ revoked atomic.Bool }

func (a *authPort) CheckSession(context.Context, gateway.Session) (bool, error) {
	return !a.revoked.Load(), nil
}

type chatPort struct {
	allowBob    atomic.Bool
	denied      atomic.Bool
	unavailable atomic.Bool
}

func (c *chatPort) GetSnapshot(_ context.Context, user string) (gateway.Snapshot, error) {
	if c.unavailable.Load() {
		return gateway.Snapshot{}, errors.New("Chat unavailable")
	}
	if user != alice && !(user == bob && c.allowBob.Load()) {
		return gateway.Snapshot{}, nil
	}
	return gateway.Snapshot{ChatIDs: []string{chat}, ReadStates: []gateway.ReadState{{ChatID: chat, UnreadCount: 2}}}, nil
}

func (c *chatPort) CheckAccess(_ context.Context, chatID, user string) (bool, error) {
	return chatID == chat && (user == alice || user == bob && c.allowBob.Load()) && !c.denied.Load(), nil
}

type app struct {
	module *gateway.Module
	server *httptest.Server
	auth   *authPort
	chats  *chatPort
	clock  *clock.Manual
	ticks  chan time.Time
}

func newApp() *app {
	a := &app{auth: &authPort{}, chats: &chatPort{}, clock: clock.NewManual(time.Now()), ticks: make(chan time.Time, 1)}
	limits := gateway.DefaultLimits()
	limits.IdentifyTimeout = 350 * time.Millisecond
	a.module = gateway.New(gateway.Deps{
		Auth: a.auth, Chats: a.chats, Clock: a.clock,
		Verify: func(raw string) (gateway.Session, error) {
			user := alice
			switch raw {
			case "alice", "renewed-alice":
			case "bob":
				user = bob
			default:
				return gateway.Session{}, errors.New("invalid test token")
			}
			return gateway.Session{AccountID: user, ID: user, ExpiresAt: a.clock.Now().Add(2 * time.Minute)}, nil
		},
		Tick: func(time.Duration) (<-chan time.Time, func()) { return a.ticks, func() {} },
	}, limits)
	a.server = httptest.NewTLSServer(transport.Handler{Module: a.module, Origins: map[string]struct{}{origin: {}}})
	return a
}

func dial(t *testing.T, a *app, from string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	return websocket.Dial(ctx, "wss"+strings.TrimPrefix(a.server.URL, "https")+"/ws", &websocket.DialOptions{
		HTTPClient: a.server.Client(), HTTPHeader: http.Header{"Origin": []string{from}},
	})
}

func open(t *testing.T, a *app) *websocket.Conn {
	t.Helper()
	c, _, err := dial(t, a, origin)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.CloseNow() })
	return c
}

func send(t *testing.T, c *websocket.Conn, msg *v1.GatewayEnvelope) {
	t.Helper()
	data, err := proto.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := c.Write(ctx, websocket.MessageBinary, data); err != nil {
		t.Fatal(err)
	}
}

func identify(t *testing.T, c *websocket.Conn, token string) {
	t.Helper()
	send(t, c, &v1.GatewayEnvelope{Payload: &v1.GatewayEnvelope_Identify{Identify: &v1.Identify{Token: token}}})
}

func recv(t *testing.T, c *websocket.Conn) (*v1.GatewayEnvelope, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	kind, data, err := c.Read(ctx)
	if err != nil {
		return nil, err
	}
	message := &v1.GatewayEnvelope{}
	if kind != websocket.MessageBinary || proto.Unmarshal(data, message) != nil {
		t.Fatal("invalid server frame")
	}
	return message, nil
}

func ready(t *testing.T, c *websocket.Conn, user string) *v1.Ready {
	t.Helper()
	frame, err := recv(t, c)
	if err != nil || frame.GetReady().GetUserId() != user {
		t.Fatalf("Ready = %v, err = %v", frame, err)
	}
	return frame.GetReady()
}

func closed(t *testing.T, conn *websocket.Conn, code int) {
	t.Helper()
	if frame, err := recv(t, conn); int(websocket.CloseStatus(err)) != code {
		t.Fatalf("want close %d, got frame=%v error=%v", code, frame, err)
	}
}

func TestWebSocketHandshakeAndReloadedReady(t *testing.T) {
	a := newApp()
	defer a.server.Close()
	if conn, response, err := dial(t, a, "https://untrusted.test"); err == nil || response == nil || response.StatusCode != http.StatusForbidden {
		if conn != nil {
			_ = conn.CloseNow()
		}
		t.Fatalf("Origin rejection: %v %v", response, err)
	}

	idle := open(t, a)
	closed(t, idle, gateway.CloseInvalidToken)
	conn := open(t, a)
	identify(t, conn, "alice")
	if result := ready(t, conn, alice); len(result.GetChatIds()) != 1 || result.ReadStates[0].UnreadCount != 2 {
		t.Fatalf("Chat snapshot: %v", result)
	}
	send(t, conn, &v1.GatewayEnvelope{Payload: &v1.GatewayEnvelope_Heartbeat{Heartbeat: &v1.Heartbeat{}}})
	if ack, err := recv(t, conn); err != nil || ack.GetHeartbeatAck() == nil {
		t.Fatalf("heartbeat ack: %v %v", ack, err)
	}
	identify(t, conn, "renewed-alice")
	ready(t, conn, alice)
	identify(t, conn, "bob")
	closed(t, conn, gateway.CloseInvalidToken)
}

func TestWebSocketRejectsInvalidInput(t *testing.T) {
	a := newApp()
	defer a.server.Close()
	for _, example := range []struct {
		name string
		kind websocket.MessageType
		data []byte
		code int
	}{
		{"text", websocket.MessageText, []byte("identify"), gateway.CloseProtocol},
		{"malformed", websocket.MessageBinary, []byte{0xff}, gateway.CloseProtocol},
		{"oversized", websocket.MessageBinary, make([]byte, transport.MaxClientFrame+1), gateway.CloseTooLarge},
	} {
		t.Run(example.name, func(t *testing.T) {
			conn := open(t, a)
			if err := conn.Write(t.Context(), example.kind, example.data); err != nil {
				t.Fatal(err)
			}
			closed(t, conn, example.code)
		})
	}
	conn := open(t, a)
	identify(t, conn, "bad-token")
	closed(t, conn, gateway.CloseInvalidToken)
}

func TestWebSocketCloseCodesFromSessionMonitor(t *testing.T) {
	for _, example := range []struct {
		name    string
		code    int
		elapsed time.Duration
		revoke  bool
	}{
		{"expired", gateway.CloseInvalidToken, 2 * time.Minute, false},
		{"heartbeat", gateway.CloseHeartbeat, time.Minute + time.Second, false},
		{"revoked", gateway.CloseRevoked, 15 * time.Second, true},
	} {
		t.Run(example.name, func(t *testing.T) {
			a := newApp()
			defer a.server.Close()
			conn := open(t, a)
			identify(t, conn, "alice")
			ready(t, conn, alice)
			a.auth.revoked.Store(example.revoke)
			a.clock.Advance(example.elapsed)
			a.ticks <- a.clock.Now()
			closed(t, conn, example.code)
		})
	}
}

func TestWebSocketWaitsForChatSnapshot(t *testing.T) {
	a := newApp()
	defer a.server.Close()
	a.chats.unavailable.Store(true)
	conn := open(t, a)
	identify(t, conn, "alice")
	closed(t, conn, gateway.CloseRetry)
}
