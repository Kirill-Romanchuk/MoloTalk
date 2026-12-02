// Package chatrpc adapts the Chat use cases to the generated Connect contract.
package chatrpc

import (
	"context"
	"errors"
	"strings"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
	"github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1/molotalkv1connect"
	"github.com/MoloTeam/MoloTalk/backend/internal/chat"
)

type ChatService interface {
	CreateDirectChat(context.Context, string, string) (chat.Dialog, error)
	CreateGroupChat(context.Context, chat.CreateGroupCommand) (chat.Dialog, error)
	AddGroupMember(context.Context, string, string, string) (chat.Dialog, error)
	RemoveGroupMember(context.Context, string, string, string) (chat.Dialog, error)
	SetGroupMemberRole(context.Context, string, string, string, string) (chat.Dialog, error)
	LeaveGroup(context.Context, string, string) (chat.GroupExit, error)
	GetChat(context.Context, string, string) (chat.Dialog, error)
	ListChats(context.Context, string, *int, string) (chat.DialogPage, error)
	SendMessage(context.Context, chat.SendTextCommand) (chat.Message, error)
	EditMessage(context.Context, chat.TextEdit) (chat.Message, error)
	DeleteMessage(context.Context, chat.MessageTarget) (chat.Message, error)
	GetMessages(context.Context, string, chat.HistoryRequest) (chat.MessagePage, error)
	ConfirmDelivery(context.Context, string, string, []string) error
	MarkRead(context.Context, string, string, []string) (chat.ReadState, error)
	GetMessageReceipts(context.Context, chat.MessageTarget) (chat.ReceiptDetails, error)
	GetReadStates(context.Context, string) ([]chat.ReadState, error)
}

// VerifyToken returns the user from a verified access token.
type VerifyToken func(context.Context, string) (string, error)

type DialogHandler struct {
	molotalkv1connect.UnimplementedChatServiceHandler
	service ChatService
	verify  VerifyToken
}

var _ molotalkv1connect.ChatServiceHandler = (*DialogHandler)(nil)

func New(service ChatService, verify VerifyToken) *DialogHandler {
	return &DialogHandler{service: service, verify: verify}
}

func (h *DialogHandler) CreateDirectChat(ctx context.Context, request *v1.CreateDirectChatRequest) (*v1.CreateDirectChatResponse, error) {
	actorID, err := h.actor(ctx)
	if err != nil {
		return nil, err
	}
	result, err := h.service.CreateDirectChat(ctx, actorID, request.GetPeerUserId())
	if err != nil {
		return nil, dialogError(err)
	}
	return &v1.CreateDirectChatResponse{Chat: dialogView(result)}, nil
}

func (h *DialogHandler) GetChat(ctx context.Context, request *v1.GetChatRequest) (*v1.GetChatResponse, error) {
	actorID, err := h.actor(ctx)
	if err != nil {
		return nil, err
	}
	result, err := h.service.GetChat(ctx, actorID, request.GetChatId())
	if err != nil {
		return nil, dialogError(err)
	}
	return &v1.GetChatResponse{Chat: dialogView(result)}, nil
}

func (h *DialogHandler) ListChats(ctx context.Context, request *v1.ListChatsRequest) (*v1.ListChatsResponse, error) {
	actorID, err := h.actor(ctx)
	if err != nil {
		return nil, err
	}
	var limit *int
	if request.Limit != nil {
		value := int(request.GetLimit())
		limit = &value
	}
	page, err := h.service.ListChats(ctx, actorID, limit, request.GetCursor())
	if err != nil {
		return nil, dialogError(err)
	}
	result := &v1.ListChatsResponse{Chats: make([]*v1.Chat, 0, len(page.Dialogs))}
	for _, dialog := range page.Dialogs {
		result.Chats = append(result.Chats, dialogView(dialog))
	}
	if page.NextCursor != "" {
		result.NextCursor = proto.String(page.NextCursor)
	}
	return result, nil
}

func (h *DialogHandler) actor(ctx context.Context) (string, error) {
	unauthenticated := connect.NewError(connect.CodeUnauthenticated, "authentication required")
	info, ok := connect.CallInfoForServerContext(ctx)
	if !ok || h.verify == nil {
		return "", unauthenticated
	}
	parts := strings.Fields(info.RequestHeader().Get("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return "", unauthenticated
	}
	actorID, err := h.verify(ctx, parts[1])
	if err != nil || actorID == "" {
		return "", unauthenticated
	}
	return actorID, nil
}

func dialogView(dialog chat.Dialog) *v1.Chat {
	kind := v1.ChatKind_CHAT_KIND_DIRECT
	if dialog.Kind == "GROUP" {
		kind = v1.ChatKind_CHAT_KIND_GROUP
	}
	result := &v1.Chat{
		Id: dialog.ID, Kind: kind, Name: dialog.Name, OwnerId: dialog.OwnerID,
		LastMessageId: dialog.LastMessageID, UnreadCount: dialog.UnreadCount,
		Members: make([]*v1.Member, 0, len(dialog.Members)),
	}
	if dialog.ClosedAt != nil {
		result.ClosedAt = timestamppb.New(*dialog.ClosedAt)
	}
	for _, member := range dialog.Members {
		role := v1.MemberRole_MEMBER_ROLE_MEMBER
		switch member.Role {
		case "OWNER":
			role = v1.MemberRole_MEMBER_ROLE_OWNER
		case "ADMIN":
			role = v1.MemberRole_MEMBER_ROLE_ADMIN
		}
		user := &v1.User{Id: member.ID, DisplayName: member.DisplayName, AvatarAttachmentId: member.AvatarAttachmentID}
		if kind == v1.ChatKind_CHAT_KIND_GROUP && member.Username != "" {
			user.Username = proto.String(member.Username)
		}
		result.Members = append(result.Members, &v1.Member{
			User: user,
			Role: role, JoinedAt: timestamppb.New(member.JoinedAt),
		})
	}
	return result
}

func dialogError(err error) error {
	switch {
	case errors.Is(err, chat.ErrInvalidDialogInput):
		return connect.NewError(connect.CodeInvalidArgument, "invalid dialog request")
	case errors.Is(err, chat.ErrDialogNotFound):
		return connect.NewError(connect.CodeNotFound, "dialog or user not found")
	case errors.Is(err, chat.ErrGroupFull):
		return connect.NewError(connect.CodeFailedPrecondition, "group member limit reached")
	case errors.Is(err, chat.ErrGroupRequired):
		return connect.NewError(connect.CodeFailedPrecondition, "operation requires an open group")
	case errors.Is(err, chat.ErrGroupForbidden):
		return connect.NewError(connect.CodePermissionDenied, "group role does not allow the operation")
	case errors.Is(err, chat.ErrGroupConflict):
		return connect.NewError(connect.CodeAlreadyExists, "group creation key already used")
	case errors.Is(err, chat.ErrDialogUnavailable):
		return connect.NewError(connect.CodeUnavailable, "dialog storage unavailable")
	case errors.Is(err, context.Canceled):
		return connect.NewError(connect.CodeCanceled, "request canceled")
	case errors.Is(err, context.DeadlineExceeded):
		return connect.NewError(connect.CodeDeadlineExceeded, "request timed out")
	default:
		return connect.NewError(connect.CodeInternal, "internal error")
	}
}
