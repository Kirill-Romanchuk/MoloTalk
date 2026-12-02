package chatrpc

import (
	"context"

	"connectrpc.com/connect/v2"

	internalv1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1"
	internalconnect "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1/molotalkinternalv1connect"
	v1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
	"github.com/MoloTeam/MoloTalk/backend/internal/chat"
)

type AttachedMedia struct {
	Client internalconnect.MediaInternalServiceClient
}

func (m AttachedMedia) ReserveAttachments(ctx context.Context, command chat.AttachmentCommand) ([]chat.MessageAttachment, error) {
	response, err := m.Client.ReserveAttachments(ctx, &internalv1.ReserveAttachmentsRequest{
		OperationId: command.ID, ChatId: command.ChatID, AuthorId: command.Author,
		AttachmentIds: command.AttachmentIDs,
	})
	if err != nil {
		switch connect.CodeOf(err) {
		case connect.CodeFailedPrecondition, connect.CodeNotFound, connect.CodeInvalidArgument:
			return nil, chat.ErrAttachmentsPending
		default:
			return nil, chat.ErrDialogUnavailable
		}
	}
	wire := response.GetAttachments()
	if len(wire) != len(command.AttachmentIDs) {
		return nil, chat.ErrDialogUnavailable
	}
	items := make([]chat.MessageAttachment, 0, len(wire))
	for i, file := range wire {
		if file.GetId() != command.AttachmentIDs[i] ||
			file.GetPurpose() != v1.AttachmentPurpose_ATTACHMENT_PURPOSE_MESSAGE_ATTACHMENT ||
			file.GetStatus() != v1.AttachmentStatus_ATTACHMENT_STATUS_READY ||
			file.GetFilename() == "" || file.GetContentType() == "" || file.GetSizeBytes() <= 0 {
			return nil, chat.ErrDialogUnavailable
		}
		items = append(items, chat.MessageAttachment{
			ID: file.GetId(), Filename: file.GetFilename(), ContentType: file.GetContentType(),
			SizeBytes: file.GetSizeBytes(), HasThumbnail: file.GetHasThumbnail(),
		})
	}
	return items, nil
}

func (m AttachedMedia) ResolveReservation(ctx context.Context, id string, confirm bool) error {
	resolution := internalv1.AttachmentReservationResolution_ATTACHMENT_RESERVATION_RESOLUTION_RELEASE
	if confirm {
		resolution = internalv1.AttachmentReservationResolution_ATTACHMENT_RESERVATION_RESOLUTION_CONFIRM
	}
	_, err := m.Client.ResolveAttachmentReservation(ctx, &internalv1.ResolveAttachmentReservationRequest{
		OperationId: id, Resolution: resolution,
	})
	if err != nil {
		return chat.ErrDialogUnavailable
	}
	return nil
}
