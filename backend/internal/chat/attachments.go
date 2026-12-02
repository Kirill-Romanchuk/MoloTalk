package chat

import (
	"context"
	"errors"
	"time"
)

type MessageAttachment struct {
	ID, Filename, ContentType string
	SizeBytes                 int32
	HasThumbnail              bool
}

type AttachmentCommand struct {
	TextInsert
	AttachmentIDs    []string
	State, Rejection string
}

const (
	CommandPrepared      = "PREPARED"
	CommandAccepted      = "ACCEPTED"
	CommandLinked        = "LINKED"
	CommandRejected      = "REJECTED"
	CommandReleased      = "RELEASED"
	RejectionAttachments = "attachments"
	RejectionAccess      = "access"
	RejectionClosed      = "closed"
)

type AttachmentCommands interface {
	PrepareAttachments(context.Context, TextInsert, []string) (AttachmentCommand, Message, error)
	AcceptAttachments(context.Context, AttachmentCommand, []MessageAttachment, time.Time) (Message, bool, error)
	RejectAttachments(context.Context, string, string, time.Time) (bool, error)
	CompleteAttachments(context.Context, string, bool) error
	ClaimAttachmentCommands(context.Context, time.Time) ([]AttachmentCommand, error)
	AllowsLinkedAttachment(context.Context, string, string, string) (bool, error)
}

type AttachmentMedia interface {
	ReserveAttachments(context.Context, AttachmentCommand) ([]MessageAttachment, error)
	ResolveReservation(context.Context, string, bool) error
}

func (m *Module) sendWithAttachments(ctx context.Context, input TextInsert, ids []string) (Message, error) {
	if m.deps.AttachmentCommands == nil || m.deps.Media == nil {
		return Message{}, ErrAttachmentsPending
	}
	if m.deps.AttachmentSendDisabled {
		return Message{}, ErrDialogUnavailable
	}
	command, message, err := m.deps.AttachmentCommands.PrepareAttachments(ctx, input, ids)
	if err != nil {
		return Message{}, err
	}
	switch command.State {
	case CommandLinked:
		return message, nil
	case CommandAccepted:
		// Avoid resealing an already accepted message on a transport retry.
		// The persisted command will finish independently of this response.
		return message, nil
	case CommandRejected, CommandReleased:
		return Message{}, rejectionError(command.Rejection)
	default:
		return m.acceptWithAttachments(ctx, command)
	}
}

func rejectionError(reason string) error {
	switch reason {
	case RejectionAccess:
		return ErrDialogNotFound
	case RejectionClosed:
		return ErrChatClosed
	default:
		return ErrAttachmentsPending
	}
}

func (m *Module) acceptWithAttachments(ctx context.Context, command AttachmentCommand) (Message, error) {
	media := m.deps.Media
	commands := m.deps.AttachmentCommands
	files, err := media.ReserveAttachments(ctx, command)
	if errors.Is(err, ErrAttachmentsPending) {
		return m.rejectWithAttachments(ctx, command, RejectionAttachments)
	}
	if err != nil {
		return Message{}, err
	}
	message, created, err := commands.AcceptAttachments(ctx, command, files, m.deps.Clock.Now())
	switch {
	case errors.Is(err, ErrDialogNotFound):
		return m.rejectWithAttachments(ctx, command, RejectionAccess)
	case errors.Is(err, ErrChatClosed):
		return m.rejectWithAttachments(ctx, command, RejectionClosed)
	case err != nil:
		return Message{}, err
	}
	if message.DeletedAt == nil && !message.AttachmentsLinked && m.resolveAttachments(ctx, command.ID, true) == nil {
		message.AttachmentsLinked = true
	}
	if created {
		m.publishMessage(ctx, MessageCreated, message)
	}
	return message, nil
}

func (m *Module) rejectWithAttachments(ctx context.Context, command AttachmentCommand, reason string) (Message, error) {
	changed, err := m.deps.AttachmentCommands.RejectAttachments(ctx, command.ID, reason, m.deps.Clock.Now())
	if err != nil {
		return Message{}, err
	}
	if changed {
		_ = m.resolveAttachments(ctx, command.ID, false)
	}
	stored, message, err := m.deps.AttachmentCommands.PrepareAttachments(ctx, command.TextInsert, command.AttachmentIDs)
	if err != nil {
		return Message{}, err
	}
	if stored.State == CommandAccepted || stored.State == CommandLinked {
		return message, nil
	}
	return Message{}, rejectionError(stored.Rejection)
}

func (m *Module) resolveAttachments(ctx context.Context, id string, confirm bool) error {
	if err := m.deps.Media.ResolveReservation(ctx, id, confirm); err != nil {
		return err
	}
	return m.deps.AttachmentCommands.CompleteAttachments(ctx, id, confirm)
}

func (m *Module) RecoverAttachments(ctx context.Context) error {
	if m.deps.Media == nil || m.deps.AttachmentCommands == nil {
		return nil
	}
	items, err := m.deps.AttachmentCommands.ClaimAttachmentCommands(ctx, m.deps.Clock.Now())
	if err != nil {
		return err
	}
	var result error
	for _, command := range items {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		switch command.State {
		case CommandPrepared:
			_, err = m.acceptWithAttachments(ctx, command)
			if errors.Is(err, ErrAttachmentsPending) || errors.Is(err, ErrChatClosed) ||
				errors.Is(err, ErrDialogNotFound) {
				err = nil // The terminal decision has already been persisted.
			}
		case CommandAccepted:
			err = m.resolveAttachments(ctx, command.ID, true)
		case CommandRejected:
			err = m.resolveAttachments(ctx, command.ID, false)
		}
		result = errors.Join(result, err)
	}
	return result
}
