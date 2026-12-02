package chatrpc

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go"
	"google.golang.org/protobuf/types/known/timestamppb"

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

func (p *Publisher) PublishMessage(ctx context.Context, change chat.MessageEvent) error {
	err := p.publishMessage(ctx, change)
	if err != nil {
		id, _ := requestid.FromContext(ctx)
		p.logger.Write(logging.Record{RequestID: id, ChatID: change.Message.ChatID, MessageID: change.Message.ID,
			Operation: "publish_" + string(change.Kind), Result: logging.ResultError})
	}
	return err
}

func (p *Publisher) publishMessage(ctx context.Context, change chat.MessageEvent) error {
	if !p.conn.IsConnected() {
		return errors.New("chat: NATS is unavailable")
	}
	item := change.Message
	event := &v1.ServerEvent{EventId: change.ID, OccurredAt: timestamppb.New(change.At)}
	switch change.Kind {
	case chat.MessageCreated:
		event.Event = &v1.ServerEvent_MessageCreated{MessageCreated: messageView(item, false)}
	case chat.MessageUpdated:
		event.Event = &v1.ServerEvent_MessageUpdated{MessageUpdated: messageView(item, false)}
	case chat.MessageDeleted:
		event.Event = &v1.ServerEvent_MessageDeleted{MessageDeleted: &v1.MessageDeleted{
			ChatId: item.ChatID, MessageId: item.ID, Revision: int32(item.Version),
		}}
	default:
		return errors.New("chat: unknown message event")
	}
	if err := p.queue(events.Audience{ChatID: item.ChatID}, event); err != nil {
		return err
	}
	return p.conn.FlushWithContext(ctx)
}

func (p *Publisher) PublishReceipts(ctx context.Context, chatID string, at time.Time, updates []chat.ReceiptEvent) error {
	err := p.publishReceipts(ctx, chatID, at, updates)
	if err != nil {
		id, _ := requestid.FromContext(ctx)
		p.logger.Write(logging.Record{RequestID: id, ChatID: chatID, Operation: "publish_receipts", Result: logging.ResultError})
	}
	return err
}

func (p *Publisher) publishReceipts(ctx context.Context, chatID string, at time.Time, updates []chat.ReceiptEvent) error {
	if !p.conn.IsConnected() {
		return errors.New("chat: NATS is unavailable")
	}
	var publishErr error
	for _, update := range updates {
		if err := ctx.Err(); err != nil {
			return errors.Join(publishErr, err)
		}
		receipt := &v1.ReceiptUpdated{ChatId: chatID, MessageId: update.MessageID}
		if update.Summary != nil {
			receipt.ReceiptSummary = receiptSummaryView(*update.Summary)
		}
		if update.Receipt != nil {
			receipt.Receipt = receiptView(*update.Receipt)
		}
		event := &v1.ServerEvent{EventId: update.ID, OccurredAt: timestamppb.New(at),
			Event: &v1.ServerEvent_ReceiptUpdated{ReceiptUpdated: receipt}}
		err := p.queue(events.Audience{ChatID: chatID, RecipientID: update.RecipientID}, event)
		publishErr = errors.Join(publishErr, err)
	}
	return errors.Join(publishErr, p.conn.FlushWithContext(ctx))
}

func (p *Publisher) PublishGroup(ctx context.Context, change chat.GroupEvent) error {
	err := p.publishGroup(ctx, change)
	if err != nil {
		id, _ := requestid.FromContext(ctx)
		p.logger.Write(logging.Record{RequestID: id, ChatID: change.ChatID,
			Operation: "publish_group", Result: logging.ResultError})
	}
	return err
}

func (p *Publisher) publishGroup(ctx context.Context, change chat.GroupEvent) error {
	if !p.conn.IsConnected() {
		return errors.New("chat: NATS is unavailable")
	}
	at := timestamppb.New(change.At)
	var publishErr error
	if change.MemberID != "" {
		event := &v1.ServerEvent{EventId: change.MembershipEventID, OccurredAt: at,
			Event: &v1.ServerEvent_MembershipChanged{MembershipChanged: &v1.MembershipChanged{
				ChatId: change.ChatID, UserId: change.MemberID,
			}}}
		publishErr = p.queue(events.Audience{ChatID: change.ChatID, FormerMemberID: change.FormerMemberID}, event)
	}
	if change.Dialog != nil {
		view := dialogView(*change.Dialog)
		view.UnreadCount = 0 // This value belongs to the viewer used to read the snapshot.
		event := &v1.ServerEvent{EventId: change.ChatEventID, OccurredAt: at,
			Event: &v1.ServerEvent_ChatChanged{ChatChanged: view}}
		publishErr = errors.Join(publishErr, p.queue(events.Audience{ChatID: change.ChatID}, event))
	}
	return errors.Join(publishErr, p.conn.FlushWithContext(ctx))
}

func (p *Publisher) queue(audience events.Audience, event *v1.ServerEvent) error {
	payload, err := events.Encode(events.Publication{Audience: audience, Event: event})
	if err != nil {
		return err
	}
	return p.conn.Publish(events.Subject, payload)
}

func (p *Publisher) Close() { p.conn.Close() }
