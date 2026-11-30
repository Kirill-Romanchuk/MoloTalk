package chat

import (
	"context"
	"errors"
	"time"
)

const MaxAcknowledgements = 100

var ErrNoReceipts = errors.New("no eligible message receipts")

type Receipt struct {
	MessageID   string
	AccountID   string
	DeliveredAt *time.Time
	ReadAt      *time.Time
}

type ReceiptSummary struct {
	Recipients int32
	Delivered  int32
	Read       int32
}

type ReceiptDetails struct {
	Summary  ReceiptSummary
	Receipts []Receipt
}

type ReadState struct {
	ChatID            string
	LastReadMessageID *string
	UnreadCount       int32
}

type Acknowledgement struct {
	ActorID, ChatID string
	MessageIDs      []string
	Read            bool
	At              time.Time
}

type ReceiptChange struct {
	AuthorID string
	Receipt  Receipt
	Summary  ReceiptSummary
}

type AckResult struct {
	State   ReadState
	Changes []ReceiptChange
}

type ReceiptRepository interface {
	UpsertMonotonic(context.Context, Acknowledgement) (AckResult, error)
	GetSummary(context.Context, MessageTarget) (ReceiptDetails, error)
	GetReadStates(context.Context, string) ([]ReadState, error)
}

type ReceiptEvents interface {
	PublishReceipts(context.Context, string, time.Time, []ReceiptEvent) error
}

type ReceiptEvent struct {
	ID, RecipientID string
	MessageID       string
	Receipt         *Receipt
	Summary         *ReceiptSummary
}

func (m *Module) ConfirmDelivery(ctx context.Context, actorID, chatID string, ids []string) error {
	_, err := m.acknowledge(ctx, actorID, chatID, ids, false)
	return err
}

func (m *Module) MarkRead(ctx context.Context, actorID, chatID string, ids []string) (ReadState, error) {
	return m.acknowledge(ctx, actorID, chatID, ids, true)
}

func (m *Module) acknowledge(ctx context.Context, actorID, chatID string, ids []string, read bool) (ReadState, error) {
	if !validDialogID(actorID) || !validDialogID(chatID) || len(ids) < 1 || len(ids) > MaxAcknowledgements {
		return ReadState{}, ErrInvalidMessageInput
	}
	seen := make(map[string]struct{}, len(ids))
	unique := make([]string, 0, len(ids))
	for _, id := range ids {
		if !validDialogID(id) {
			return ReadState{}, ErrInvalidMessageInput
		}
		if _, exists := seen[id]; !exists {
			seen[id] = struct{}{}
			unique = append(unique, id)
		}
	}
	if m.deps.Receipts == nil || m.deps.Clock == nil {
		return ReadState{}, ErrDialogUnavailable
	}
	result, err := m.deps.Receipts.UpsertMonotonic(ctx, Acknowledgement{
		ActorID: actorID, ChatID: chatID, MessageIDs: unique, Read: read, At: m.deps.Clock.Now(),
	})
	if err != nil {
		return ReadState{}, err
	}
	if len(result.Changes) > 0 {
		m.publishReceipts(ctx, chatID, result.Changes)
	}
	return result.State, nil
}

func (m *Module) GetMessageReceipts(ctx context.Context, target MessageTarget) (ReceiptDetails, error) {
	if !target.valid() {
		return ReceiptDetails{}, ErrInvalidMessageInput
	}
	if m.deps.Receipts == nil {
		return ReceiptDetails{}, ErrDialogUnavailable
	}
	return m.deps.Receipts.GetSummary(ctx, target)
}

func (m *Module) GetReadStates(ctx context.Context, actorID string) ([]ReadState, error) {
	if !validDialogID(actorID) {
		return nil, ErrInvalidDialogInput
	}
	if m.deps.Receipts == nil {
		return nil, ErrDialogUnavailable
	}
	return m.deps.Receipts.GetReadStates(ctx, actorID)
}

func (m *Module) publishReceipts(ctx context.Context, chatID string, changes []ReceiptChange) {
	if m.deps.ReceiptEvents == nil || m.deps.IDs == nil {
		return
	}
	at := m.deps.Clock.Now()
	events := make([]ReceiptEvent, 0, 2*len(changes))
	for _, change := range changes {
		for _, event := range []ReceiptEvent{
			{RecipientID: change.AuthorID, MessageID: change.Receipt.MessageID, Summary: &change.Summary},
			{RecipientID: change.Receipt.AccountID, MessageID: change.Receipt.MessageID, Receipt: &change.Receipt},
		} {
			id, err := m.deps.IDs.NewID()
			if err == nil {
				event.ID = id.String()
				events = append(events, event)
			}
		}
	}
	if len(events) == 0 {
		return
	}
	publish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 150*time.Millisecond)
	defer cancel()
	_ = m.deps.ReceiptEvents.PublishReceipts(publish, chatID, at, events)
}
