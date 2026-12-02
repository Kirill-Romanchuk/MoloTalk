package main

import (
	"context"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	v1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
)

func (h handlers) GetPresence(ctx context.Context, r *v1.GetPresenceRequest) (*v1.GetPresenceResponse, error) {
	unauthenticated := connect.NewError(connect.CodeUnauthenticated, "authentication required")
	call, ok := connect.CallInfoForServerContext(ctx)
	if !ok || h.verify == nil {
		return nil, unauthenticated
	}
	token := strings.Fields(call.RequestHeader().Get("Authorization"))
	if len(token) != 2 || !strings.EqualFold(token[0], "Bearer") {
		return nil, unauthenticated
	}
	claims, err := h.verify(token[1])
	if err != nil || claims.UserID == "" {
		return nil, unauthenticated
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	values, err := h.module.Get(ctx, claims.UserID, r.UserIds)
	if err != nil {
		return nil, rpcError(err)
	}
	res := &v1.GetPresenceResponse{Presences: make([]*v1.Presence, 0, len(values))}
	for _, value := range values {
		res.Presences = append(res.Presences, statusView(value))
	}
	return res, nil
}
