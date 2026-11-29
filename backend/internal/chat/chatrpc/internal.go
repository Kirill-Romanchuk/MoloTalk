package chatrpc

import (
	"context"

	internalv1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1"
	"github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1/molotalkinternalv1connect"
	v1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
	"github.com/MoloTeam/MoloTalk/backend/internal/chat"
)

type AccessService interface {
	CheckChatAccess(context.Context, string, string, *string) (bool, error)
	GetUserChatIds(context.Context, string) ([]chat.DialogReadState, error)
}

// InternalHandler is mounted only on the internal RPC server, which verifies the caller.
type InternalHandler struct {
	service AccessService
}

var _ molotalkinternalv1connect.ChatInternalServiceHandler = (*InternalHandler)(nil)

func NewInternal(service AccessService) *InternalHandler {
	return &InternalHandler{service: service}
}

func (h *InternalHandler) CheckChatAccess(ctx context.Context, req *internalv1.CheckChatAccessRequest) (*internalv1.CheckChatAccessResponse, error) {
	allowed, err := h.service.CheckChatAccess(ctx, req.GetUserId(), req.GetChatId(), req.AttachmentId)
	if err != nil {
		return nil, dialogError(err)
	}
	return &internalv1.CheckChatAccessResponse{Allowed: allowed}, nil
}

func (h *InternalHandler) GetUserChatIds(ctx context.Context, req *internalv1.GetUserChatIdsRequest) (*internalv1.GetUserChatIdsResponse, error) {
	states, err := h.service.GetUserChatIds(ctx, req.GetUserId())
	if err != nil {
		return nil, dialogError(err)
	}
	result := &internalv1.GetUserChatIdsResponse{
		ChatIds: make([]string, 0, len(states)), ReadStates: make([]*v1.ReadState, 0, len(states)),
	}
	for _, state := range states {
		result.ChatIds = append(result.ChatIds, state.ChatID)
		result.ReadStates = append(result.ReadStates, &v1.ReadState{
			ChatId: state.ChatID, LastReadMessageId: state.LastReadMessageID, UnreadCount: state.UnreadCount,
		})
	}
	return result, nil
}
