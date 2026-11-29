package transport

import (
	"context"
	"net/http"
	"net/url"

	"buf.build/go/protovalidate"
	"github.com/coder/websocket"
	"google.golang.org/protobuf/proto"

	v1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
	"github.com/MoloTeam/MoloTalk/backend/internal/gateway"
)

const MaxClientFrame = 16 * 1024

type Handler struct {
	Module  *gateway.Module
	Origins map[string]struct{}
}

func (h Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	if _, allowed := h.Origins[origin]; !allowed {
		http.Error(w, "WebSocket origin is not allowed", http.StatusForbidden)
		return
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Host == "" {
		http.Error(w, "WebSocket origin is not allowed", http.StatusForbidden)
		return
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{parsed.Host}})
	if err != nil {
		return
	}
	conn.SetReadLimit(MaxClientFrame)
	s := &socket{conn: conn, incoming: make(chan incoming, 1), done: make(chan struct{})}
	go s.receive()
	h.Module.Serve(r.Context(), s)
}

type incoming struct {
	frame gateway.Frame
	err   error
}

type socket struct {
	conn     *websocket.Conn
	incoming chan incoming
	done     chan struct{}
}

func (s *socket) receive() {
	for {
		// The gateway enforces its own deadlines and writes the final close code.
		// Canceling a library Read context would close the network first.
		kind, bytes, err := s.conn.Read(context.Background())
		result := incoming{err: err}
		if err == nil {
			result.frame, result.err = decodeClient(kind, bytes)
		}
		select {
		case <-s.done:
			return
		case s.incoming <- result:
		}
		if result.err != nil {
			// A protocol error must still allow Close to consume the peer's reply.
			return
		}
	}
}

func decodeClient(kind websocket.MessageType, bytes []byte) (gateway.Frame, error) {
	if kind != websocket.MessageBinary {
		return gateway.Frame{}, gateway.CloseError(gateway.CloseProtocol)
	}
	message := &v1.GatewayEnvelope{}
	if proto.Unmarshal(bytes, message) != nil || protovalidate.Validate(message) != nil {
		return gateway.Frame{}, gateway.CloseError(gateway.CloseProtocol)
	}
	switch body := message.Payload.(type) {
	case *v1.GatewayEnvelope_Identify:
		token := body.Identify.GetToken()
		return gateway.Frame{Identify: &token}, nil
	case *v1.GatewayEnvelope_Heartbeat:
		return gateway.Frame{Heartbeat: true}, nil
	default:
		return gateway.Frame{}, gateway.CloseError(gateway.CloseProtocol)
	}
}

func (s *socket) Read(ctx context.Context) (gateway.Frame, error) {
	select {
	case message := <-s.incoming:
		return message.frame, message.err
	case <-ctx.Done():
		return gateway.Frame{}, ctx.Err()
	}
}

func (s *socket) Write(ctx context.Context, frame gateway.Outbound) error {
	out := &v1.GatewayEnvelope{}
	switch {
	case frame.Ready != nil:
		ready := &v1.Ready{UserId: frame.Ready.UserID, ChatIds: frame.Ready.ChatIDs}
		for _, state := range frame.Ready.ReadStates {
			ready.ReadStates = append(ready.ReadStates, &v1.ReadState{
				ChatId: state.ChatID, LastReadMessageId: state.LastReadMessageID, UnreadCount: state.UnreadCount,
			})
		}
		out.Payload = &v1.GatewayEnvelope_Ready{Ready: ready}
	case frame.HeartbeatAck:
		out.Payload = &v1.GatewayEnvelope_HeartbeatAck{HeartbeatAck: &v1.HeartbeatAck{}}
	default:
		out.Payload = &v1.GatewayEnvelope_ServerEvent{ServerEvent: &v1.ServerEvent{}}
		if err := proto.Unmarshal(frame.Event, out.GetServerEvent()); err != nil {
			return err
		}
	}
	data, err := proto.Marshal(out)
	if err != nil {
		return err
	}
	return s.conn.Write(ctx, websocket.MessageBinary, data)
}

func (s *socket) Close(code int) {
	close(s.done)
	_ = s.conn.Close(websocket.StatusCode(code), "")
}
