package api

import (
	"context"
	"log/slog"

	internalv1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1"
	"github.com/MoloTeam/MoloTalk/backend/internal/auth"
)

type SessionInspector interface {
	IntrospectSession(ctx context.Context, claims auth.Claims) (bool, error)
}

// InternalHandler serves the procedure on the authenticated internal listener.
type InternalHandler struct {
	sessions SessionInspector
	logger   *slog.Logger
}

func NewInternal(sessions SessionInspector, logger *slog.Logger) *InternalHandler {
	return &InternalHandler{sessions: sessions, logger: logger}
}

func (h *InternalHandler) IntrospectSession(ctx context.Context, request *internalv1.IntrospectSessionRequest) (*internalv1.IntrospectSessionResponse, error) {
	active, err := h.sessions.IntrospectSession(ctx, auth.Claims{
		AccountID: request.GetUserId(),
		SessionID: request.GetSessionId(),
	})
	if err != nil {
		return nil, mapError(ctx, h.logger, err)
	}
	return &internalv1.IntrospectSessionResponse{Active: active}, nil
}
