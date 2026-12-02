package chatrpc

import (
	"context"
	"errors"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
	"github.com/MoloTeam/MoloTalk/backend/internal/chat"
)

func (h *DialogHandler) SendMessage(ctx context.Context, req *v1.SendMessageRequest) (*v1.SendMessageResponse, error) {
	actor, err := h.actor(ctx)
	if err != nil {
		return nil, err
	}
	message, err := h.service.SendMessage(ctx, chat.SendTextCommand{
		ActorID: actor, ChatID: req.GetChatId(), ClientID: req.GetClientMessageId(),
		Text: req.GetText(), AttachmentIDs: req.GetAttachmentIds(),
	})
	if err != nil {
		return nil, messageError(err)
	}
	return &v1.SendMessageResponse{Message: messageView(message, true)}, nil
}

func (h *DialogHandler) EditMessage(ctx context.Context, req *v1.EditMessageRequest) (*v1.EditMessageResponse, error) {
	actor, err := h.actor(ctx)
	if err != nil {
		return nil, err
	}
	message, err := h.service.EditMessage(ctx, chat.TextEdit{
		MessageTarget:    chat.MessageTarget{ActorID: actor, ChatID: req.GetChatId(), MessageID: req.GetMessageId()},
		ExpectedRevision: req.GetExpectedRevision(), Text: req.Text,
	})
	if err != nil {
		return nil, messageError(err)
	}
	return &v1.EditMessageResponse{Message: messageView(message, true)}, nil
}

func (h *DialogHandler) DeleteMessage(ctx context.Context, req *v1.DeleteMessageRequest) (*v1.DeleteMessageResponse, error) {
	actor, err := h.actor(ctx)
	if err != nil {
		return nil, err
	}
	message, err := h.service.DeleteMessage(ctx, chat.MessageTarget{
		ActorID: actor, ChatID: req.GetChatId(), MessageID: req.GetMessageId(),
	})
	if err != nil {
		return nil, messageError(err)
	}
	return &v1.DeleteMessageResponse{MessageId: message.ID, Revision: int32(message.Version)}, nil
}

func (h *DialogHandler) GetMessages(ctx context.Context, req *v1.GetMessagesRequest) (*v1.GetMessagesResponse, error) {
	actor, err := h.actor(ctx)
	if err != nil {
		return nil, err
	}
	request := chat.HistoryRequest{ChatID: req.GetChatId(), Cursor: req.Cursor, From: req.FromMessageId, To: req.ToMessageId}
	if req.Mode != nil {
		mode := wireModes[req.GetMode()]
		request.Mode = &mode
	}
	if req.Limit != nil {
		value := int(req.GetLimit())
		request.Limit = &value
	}
	page, err := h.service.GetMessages(ctx, actor, request)
	if err != nil {
		return nil, messageError(err)
	}
	result := &v1.GetMessagesResponse{Messages: make([]*v1.Message, 0, len(page.Messages)), HasMore: page.Cursor != ""}
	if result.HasMore {
		result.NextCursor = proto.String(page.Cursor)
	}
	for _, item := range page.Messages {
		result.Messages = append(result.Messages, messageView(item, item.Author == actor))
	}
	return result, nil
}

var wireModes = map[v1.MessageQueryMode]chat.HistoryMode{
	v1.MessageQueryMode_MESSAGE_QUERY_MODE_LATEST: chat.HistoryLatest,
	v1.MessageQueryMode_MESSAGE_QUERY_MODE_BEFORE: chat.HistoryBefore,
	v1.MessageQueryMode_MESSAGE_QUERY_MODE_AFTER:  chat.HistoryAfter,
	v1.MessageQueryMode_MESSAGE_QUERY_MODE_RANGE:  chat.HistoryRange,
}

func messageView(item chat.Message, includeSummary bool) *v1.Message {
	view := &v1.Message{
		Id: item.ID, ChatId: item.ChatID, AuthorId: item.Author, ClientMessageId: item.ClientID,
		Revision: int32(item.Version), CreatedAt: timestamppb.New(item.CreatedAt),
		Author: &v1.User{Id: item.Author, DisplayName: item.AuthorProfile.DisplayName,
			AvatarAttachmentId: item.AuthorProfile.AvatarAttachmentID},
	}
	if item.EditedAt != nil {
		view.EditedAt = timestamppb.New(*item.EditedAt)
	}
	if item.DeletedAt != nil {
		view.DeletedAt = timestamppb.New(*item.DeletedAt)
	} else {
		view.Text = proto.String(item.Body)
		view.AttachmentsLinked = len(item.Attachments) == 0 || item.AttachmentsLinked
		for _, file := range item.Attachments {
			view.Attachments = append(view.Attachments, &v1.Attachment{
				Id: file.ID, Filename: file.Filename, ContentType: file.ContentType,
				SizeBytes: file.SizeBytes, HasThumbnail: file.HasThumbnail,
				Purpose: v1.AttachmentPurpose_ATTACHMENT_PURPOSE_MESSAGE_ATTACHMENT,
				Status:  v1.AttachmentStatus_ATTACHMENT_STATUS_READY,
			})
		}
		if includeSummary && item.ReceiptSummary != nil {
			view.ReceiptSummary = receiptSummaryView(*item.ReceiptSummary)
		}
	}
	return view
}

func messageError(err error) error {
	switch {
	case errors.Is(err, chat.ErrNoReceipts):
		return connect.NewError(connect.CodePermissionDenied, "no eligible message receipts")
	case errors.Is(err, chat.ErrMessageAuthor):
		return connect.NewError(connect.CodePermissionDenied, "message belongs to another author")
	case errors.Is(err, chat.ErrMessageRevision):
		return connect.NewError(connect.CodeAborted, "message revision changed")
	case errors.Is(err, chat.ErrMessageDeleted):
		return connect.NewError(connect.CodeFailedPrecondition, "message is deleted")
	case errors.Is(err, chat.ErrRevisionLimit):
		return connect.NewError(connect.CodeFailedPrecondition, "message revision limit reached")
	case errors.Is(err, chat.ErrInvalidMessageInput):
		return connect.NewError(connect.CodeInvalidArgument, "invalid message request")
	case errors.Is(err, chat.ErrMessageConflict):
		return connect.NewError(connect.CodeAlreadyExists, "message key already used for a different command")
	case errors.Is(err, chat.ErrAttachmentsPending):
		return connect.NewError(connect.CodeFailedPrecondition, chat.ErrAttachmentsPending.Error())
	case errors.Is(err, chat.ErrChatClosed):
		return connect.NewError(connect.CodeFailedPrecondition, "chat is closed")
	default:
		return dialogError(err)
	}
}
