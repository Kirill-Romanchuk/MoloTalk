package chatrpc_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1/molotalkv1connect"
	"github.com/MoloTeam/MoloTalk/backend/internal/chat"
	"github.com/MoloTeam/MoloTalk/backend/internal/chat/chatrpc"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/rpc"
)

type service struct {
	chatrpc.ChatService
	actor   string
	calls   int
	edited  chat.TextEdit
	deleted chat.MessageTarget
}

const (
	actor = "01ARZ3NDEKTSV4RRFFQ69G5FA1"
	peer  = "01ARZ3NDEKTSV4RRFFQ69G5FA2"
	id    = "01ARZ3NDEKTSV4RRFFQ69G5FA4"
)

func (s *service) CreateDirectChat(_ context.Context, actorID, peerID string) (chat.Dialog, error) {
	s.actor = actorID
	s.calls++
	return chat.Dialog{
		ID: id, Kind: "DIRECT",
		Members: []chat.Member{{ID: peerID, DisplayName: "Bob", JoinedAt: time.Unix(1, 0)}},
	}, nil
}

func (s *service) GetChat(context.Context, string, string) (chat.Dialog, error) {
	return chat.Dialog{}, chat.ErrDialogNotFound
}

func (s *service) ListChats(context.Context, string, *int, string) (chat.DialogPage, error) {
	return chat.DialogPage{}, nil
}

func (s *service) SendMessage(context.Context, chat.SendTextCommand) (chat.Message, error) {
	return chat.Message{}, chat.ErrMessageConflict
}

func (s *service) GetMessages(context.Context, string, chat.HistoryRequest) (chat.MessagePage, error) {
	return chat.MessagePage{}, chat.ErrDialogNotFound
}

func (s *service) EditMessage(_ context.Context, edit chat.TextEdit) (chat.Message, error) {
	s.edited = edit
	return chat.Message{}, chat.ErrMessageRevision
}

func (s *service) DeleteMessage(_ context.Context, target chat.MessageTarget) (chat.Message, error) {
	s.deleted = target
	return chat.Message{}, chat.ErrMessageAuthor
}

func (s *service) ConfirmDelivery(context.Context, string, string, []string) error {
	return chat.ErrNoReceipts
}

func (s *service) MarkRead(context.Context, string, string, []string) (chat.ReadState, error) {
	return chat.ReadState{}, chat.ErrNoReceipts
}

func (s *service) GetMessageReceipts(context.Context, chat.MessageTarget) (chat.ReceiptDetails, error) {
	return chat.ReceiptDetails{}, chat.ErrMessageAuthor
}

func (s *service) GetReadStates(context.Context, string) ([]chat.ReadState, error) {
	return []chat.ReadState{{ChatID: id}}, nil
}

func TestPublicChatTransportUsesVerifiedActor(t *testing.T) {
	t.Parallel()
	s := &service{}
	server := rpc.NewServer()
	molotalkv1connect.RegisterChatServiceHandler(server, chatrpc.New(s, func(_ context.Context, token string) (string, error) {
		if token != "valid" {
			return "", errors.New("invalid access token")
		}
		return actor, nil
	}))
	mux := http.NewServeMux()
	rpc.Mount(mux, server)
	h := httptest.NewServer(mux)
	t.Cleanup(h.Close)

	post := func(method, bearer, payload string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
			h.URL+"/molotalk.v1.ChatService/"+method, strings.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Connect-Protocol-Version", "1")
		req.Header.Set("Content-Type", "application/json")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		response, err := h.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		b, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, string(b)
	}

	input := `{"peerUserId":"` + peer + `"}`
	for _, token := range []string{"", "invalid"} {
		if status, _ := post("CreateDirectChat", token, input); status != http.StatusUnauthorized || s.calls != 0 {
			t.Fatalf("unauthenticated request reached service: status=%d calls=%d", status, s.calls)
		}
	}
	status, body := post("CreateDirectChat", "valid", input)
	if status != http.StatusOK || s.actor != actor || !strings.Contains(body, id) || strings.Contains(body, "identifier") {
		t.Fatalf("create status=%d actor=%q body=%s", status, s.actor, body)
	}
	if status, _ := post("GetChat", "valid", `{"chatId":"`+id+`"}`); status != http.StatusNotFound {
		t.Fatalf("missing chat: status=%d", status)
	}
	message := `{"chatId":"` + id + `","messageId":"` + peer + `"`
	for _, example := range []struct {
		method   string
		request  string
		wantCode int
		wantBody string
	}{
		{"EditMessage", message + `,"expectedRevision":2,"text":"next"}`, http.StatusConflict, `"code":"aborted"`},
		{"DeleteMessage", message + `}`, http.StatusForbidden, `"code":"permission_denied"`},
	} {
		if status, _ := post(example.method, "invalid", example.request); status != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s: status=%d", example.method, status)
		}
		if status, body := post(example.method, "valid", example.request); status != example.wantCode || !strings.Contains(body, example.wantBody) {
			t.Fatalf("%s status=%d body=%s", example.method, status, body)
		}
	}
	ack := `{"chatId":"` + id + `","messageIds":["` + peer + `"]}`
	for _, method := range []string{"ConfirmDelivery", "MarkRead"} {
		if status, _ := post(method, "invalid", ack); status != http.StatusUnauthorized {
			t.Fatalf("%s allowed an invalid token: status=%d", method, status)
		}
		if status, body := post(method, "valid", ack); status != http.StatusForbidden || !strings.Contains(body, "permission_denied") {
			t.Fatalf("%s status=%d body=%s", method, status, body)
		}
	}
	if status, _ := post("GetMessageReceipts", "valid", message+`}`); status != http.StatusForbidden {
		t.Fatalf("receipt details exposed: status=%d", status)
	}
	if status, body := post("GetReadStates", "valid", `{}`); status != http.StatusOK || !strings.Contains(body, id) {
		t.Fatalf("read states status=%d body=%s", status, body)
	}

	wantTarget := chat.MessageTarget{ActorID: actor, ChatID: id, MessageID: peer}
	if s.edited.MessageTarget != wantTarget || s.edited.ExpectedRevision != 2 || s.edited.Text == nil || *s.edited.Text != "next" || s.deleted != wantTarget {
		t.Fatalf("mutation did not use the verified actor and request fields: edit=%+v delete=%+v", s.edited, s.deleted)
	}
}
