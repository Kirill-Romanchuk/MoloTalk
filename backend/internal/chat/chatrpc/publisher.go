package chatrpc

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go"

	v1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
	"github.com/MoloTeam/MoloTalk/backend/internal/chat"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/events"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/logging"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/requestid"
)

type Publisher struct {
	conn   *nats.Conn
	logger *logging.Logger
}

func OpenPublisher(address string, logger *logging.Logger) (*Publisher, error) {
	conn, err := nats.Connect(address, nats.Name("molotalk-chat"), nats.RetryOnFailedConnect(true),
		nats.MaxReconnects(-1), nats.ReconnectBufSize(-1))
	if err != nil {
		return nil, errors.New("chat: cannot configure NATS publisher")
	}
	return &Publisher{conn: conn, logger: logger}, nil
}

func (p *Publisher) PublishCreated(ctx context.Context, item chat.Message) error {
	err := p.publishCreated(ctx, item)
	if err != nil {
		id, _ := requestid.FromContext(ctx)
		p.logger.Write(logging.Record{RequestID: id, ChatID: item.ChatID, MessageID: item.ID,
			Operation: "publish_message_created", Result: logging.ResultError})
	}
	return err
}

func (p *Publisher) publishCreated(ctx context.Context, item chat.Message) error {
	if !p.conn.IsConnected() {
		return errors.New("chat: NATS is unavailable")
	}
	view := messageView(item)
	payload, err := events.Encode(events.Publication{
		Audience: events.Audience{ChatID: item.ChatID},
		Event: &v1.ServerEvent{EventId: item.ID, OccurredAt: view.CreatedAt,
			Event: &v1.ServerEvent_MessageCreated{MessageCreated: view}},
	})
	if err != nil {
		return err
	}
	if err := p.conn.Publish(events.Subject, payload); err != nil {
		return err
	}
	return p.conn.FlushWithContext(ctx)
}

func (p *Publisher) Close() { p.conn.Close() }
