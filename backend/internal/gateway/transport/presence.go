package transport

import (
	"context"

	internalv1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1"
	internalconnect "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1/molotalkinternalv1connect"
	"github.com/MoloTeam/MoloTalk/backend/internal/gateway"
)

type Presence struct {
	Client internalconnect.PresenceInternalServiceClient
}

func (p Presence) Renew(ctx context.Context, s gateway.Session, conn string) error {
	_, err := p.Client.Heartbeat(ctx, &internalv1.HeartbeatRequest{UserId: s.AccountID, SessionId: s.ID, ConnectionId: conn})
	return err
}
func (p Presence) Disconnect(ctx context.Context, s gateway.Session, conn string) error {
	_, err := p.Client.Disconnect(ctx, &internalv1.DisconnectRequest{UserId: s.AccountID, SessionId: s.ID, ConnectionId: conn})
	return err
}
func (s *socket) Ping(ctx context.Context) error { return s.conn.Ping(ctx) }
