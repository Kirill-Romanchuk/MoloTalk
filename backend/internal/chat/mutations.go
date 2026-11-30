package chat

import (
	"context"
	"errors"
	"strings"
	"time"
)

var (
	ErrMessageAuthor   = errors.New("message belongs to another author")
	ErrMessageRevision = errors.New("message revision changed")
	ErrMessageDeleted  = errors.New("message is deleted")
	ErrRevisionLimit   = errors.New("message revision limit reached")
)

type MessageTarget struct {
	ActorID, ChatID, MessageID string
}

type TextEdit struct {
	MessageTarget
	ExpectedRevision int32
	Text             *string
	At               time.Time
}

type MessageEventKind string

const (
	MessageCreated MessageEventKind = "message_created"
	MessageUpdated MessageEventKind = "message_updated"
	MessageDeleted MessageEventKind = "message_deleted"
)

type MessageEvent struct {
	ID      string
	Kind    MessageEventKind
	Message Message
	At      time.Time
}

func (m *Module) EditMessage(ctx context.Context, input TextEdit) (Message, error) {
	if !input.MessageTarget.valid() || input.ExpectedRevision < 1 {
		return Message{}, ErrInvalidMessageInput
	}
	if input.Text != nil {
		if !validMessageText(*input.Text) {
			return Message{}, ErrInvalidMessageInput
		}
		if strings.TrimSpace(*input.Text) == "" {
			empty := ""
			input.Text = &empty
		}
	}
	if m.deps.Texts == nil || m.deps.Clock == nil {
		return Message{}, ErrDialogUnavailable
	}
	input.At = m.deps.Clock.Now()
	message, changed, err := m.deps.Texts.EditText(ctx, input)
	if err == nil && changed {
		m.publishMessage(ctx, MessageUpdated, message)
	}
	return message, err
}

func (m *Module) DeleteMessage(ctx context.Context, target MessageTarget) (Message, error) {
	if !target.valid() {
		return Message{}, ErrInvalidMessageInput
	}
	if m.deps.Texts == nil || m.deps.Clock == nil {
		return Message{}, ErrDialogUnavailable
	}
	message, changed, err := m.deps.Texts.DeleteText(ctx, target, m.deps.Clock.Now())
	if err == nil && changed {
		m.publishMessage(ctx, MessageDeleted, message)
	}
	return message, err
}

func (t MessageTarget) valid() bool {
	return validDialogID(t.ActorID) && validDialogID(t.ChatID) && validDialogID(t.MessageID)
}

func (m *Module) publishMessage(ctx context.Context, kind MessageEventKind, message Message) {
	if m.deps.Events == nil {
		return
	}
	event := MessageEvent{ID: message.ID, Kind: kind, Message: message, At: message.CreatedAt}
	if kind == MessageUpdated {
		event.At = *message.EditedAt
	}
	if kind == MessageDeleted {
		event.At = *message.DeletedAt
	}
	if kind != MessageCreated {
		event.ID = ""
		if m.deps.IDs != nil {
			if id, err := m.deps.IDs.NewID(); err == nil {
				event.ID = id.String()
			}
		}
	}
	publish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 150*time.Millisecond)
	defer cancel()
	_ = m.deps.Events.PublishMessage(publish, event)
}
