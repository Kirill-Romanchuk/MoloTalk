package transport

import (
	"context"

	internalv1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1"
	internalconnect "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1/molotalkinternalv1connect"
	"github.com/MoloTeam/MoloTalk/backend/internal/gateway"
)

type Auth struct {
	Client internalconnect.AuthInternalServiceClient
}

func (a Auth) CheckSession(ctx context.Context, session gateway.Session) (bool, error) {
	response, err := a.Client.IntrospectSession(ctx, &internalv1.IntrospectSessionRequest{
		UserId: session.AccountID, SessionId: session.ID,
	})
	return response.GetActive(), err
}

type Chats struct {
	Client internalconnect.ChatInternalServiceClient
}

func (c Chats) GetSnapshot(ctx context.Context, accountID string) (gateway.Snapshot, error) {
	response, err := c.Client.GetUserChatIds(ctx, &internalv1.GetUserChatIdsRequest{UserId: accountID})
	if err != nil {
		return gateway.Snapshot{}, err
	}
	states := make([]gateway.ReadState, 0, len(response.GetReadStates()))
	for _, state := range response.GetReadStates() {
		states = append(states, gateway.ReadState{ChatID: state.GetChatId(),
			LastReadMessageID: state.LastReadMessageId, UnreadCount: state.GetUnreadCount()})
	}
	return gateway.Snapshot{ChatIDs: response.GetChatIds(), ReadStates: states}, nil
}

func (c Chats) CheckAccess(ctx context.Context, chatID, accountID string) (bool, error) {
	response, err := c.Client.CheckChatAccess(ctx, &internalv1.CheckChatAccessRequest{ChatId: chatID, UserId: accountID})
	return response.GetAllowed(), err
}
