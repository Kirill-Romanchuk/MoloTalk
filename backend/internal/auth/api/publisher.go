package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
	"github.com/MoloTeam/MoloTalk/backend/internal/auth"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/events"
)

type ProfilePublisher struct {
	conn   *nats.Conn
	logger *slog.Logger
}

func OpenProfilePublisher(address string, logger *slog.Logger) (*ProfilePublisher, error) {
	conn, err := nats.Connect(address, nats.Name("molotalk-auth"), nats.RetryOnFailedConnect(true),
		nats.MaxReconnects(-1), nats.ReconnectBufSize(-1))
	if err != nil {
		return nil, errors.New("auth: cannot configure NATS publisher")
	}
	return &ProfilePublisher{conn: conn, logger: logger}, nil
}

func (p *ProfilePublisher) PublishProfile(ctx context.Context, change auth.ProfileChange) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := p.publish(ctx, change); err != nil {
		logFailure(ctx, p.logger, "profile_publish_failed")
	}
}

func (p *ProfilePublisher) publish(ctx context.Context, change auth.ProfileChange) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !p.conn.IsConnected() {
		return errors.New("auth: NATS is unavailable")
	}
	profile := change.Profile
	event := &v1.ServerEvent{
		EventId: change.ID, OccurredAt: timestamppb.New(change.At),
		Event: &v1.ServerEvent_ProfileChanged{ProfileChanged: &v1.PublicProfile{
			Id: profile.ID, DisplayName: profile.DisplayName, AvatarAttachmentId: profile.AvatarAttachmentID,
		}},
	}
	payload, err := events.Encode(events.Publication{Audience: events.Audience{ProfileOwnerID: profile.ID}, Event: event})
	if err != nil {
		return err
	}
	if err := p.conn.Publish(events.Subject, payload); err != nil {
		return err
	}
	return p.conn.FlushWithContext(ctx)
}

func (p *ProfilePublisher) Close() {
	p.conn.Close()
}
