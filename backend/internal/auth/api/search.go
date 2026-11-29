package api

import (
	"context"

	"google.golang.org/protobuf/proto"

	molotalkv1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
)

// SearchUsers возвращает публичные профили по проверенному access JWT.
func (h *Handler) SearchUsers(ctx context.Context, request *molotalkv1.SearchUsersRequest) (*molotalkv1.SearchUsersResponse, error) {
	claims, err := h.authenticate(ctx)
	if err != nil {
		return nil, err
	}
	results, err := h.service.SearchUsers(ctx, claims.AccountID, request.GetQuery(), request.Limit)
	if err != nil {
		return nil, mapError(ctx, h.logger, err)
	}
	users := make([]*molotalkv1.User, len(results))
	for i, result := range results {
		users[i] = &molotalkv1.User{
			Id:                 result.ID,
			Username:           proto.String(result.Username),
			DisplayName:        result.DisplayName,
			AvatarAttachmentId: result.AvatarAttachmentID,
		}
	}
	return &molotalkv1.SearchUsersResponse{Users: users}, nil
}
