package transport

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go"
	"google.golang.org/protobuf/proto"

	"github.com/MoloTeam/MoloTalk/backend/internal/gateway"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/events"
)

type Broker struct {
	conn *nats.Conn
	sub  *nats.Subscription
}

func OpenBroker(address string, publish func(gateway.Event)) (*Broker, error) {
	conn, err := nats.Connect(address, nats.Name("molotalk-gateway"), nats.RetryOnFailedConnect(true), nats.MaxReconnects(-1))
	if err != nil {
		return nil, errors.New("gateway: cannot open NATS connection")
	}
	sub, err := conn.Subscribe(events.Subject, func(message *nats.Msg) {
		publication, err := events.Decode(message.Data)
		if err != nil {
			return
		}
		event, err := proto.Marshal(publication.Event)
		if err != nil {
			return
		}
		publish(gateway.Event{
			ChatID: publication.Audience.ChatID, RecipientID: publication.Audience.RecipientID,
			FormerMemberID: publication.Audience.FormerMemberID, ProfileOwnerID: publication.Audience.ProfileOwnerID,
			PresenceUserID: publication.Audience.PresenceUserID, Payload: event,
		})
	})
	if err != nil {
		conn.Close()
		return nil, errors.New("gateway: cannot subscribe to NATS events")
	}
	if err := sub.SetPendingLimits(256, 8*1024*1024); err != nil {
		conn.Close()
		return nil, errors.New("gateway: cannot limit pending NATS events")
	}
	return &Broker{conn: conn, sub: sub}, nil
}

func (b *Broker) Check(ctx context.Context) error {
	if !b.conn.IsConnected() {
		return errors.New("gateway: NATS is unavailable")
	}
	return b.conn.FlushWithContext(ctx)
}

func (b *Broker) Close() {
	_ = b.sub.Unsubscribe()
	b.conn.Close()
}
