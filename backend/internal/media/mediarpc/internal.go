package mediarpc

import (
	"context"

	"google.golang.org/protobuf/types/known/emptypb"

	internalv1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1"
	internalconnect "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1/molotalkinternalv1connect"
	v1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
	"github.com/MoloTeam/MoloTalk/backend/internal/media"
)

var _ internalconnect.MediaInternalServiceHandler = (*Handler)(nil)

func (h *Handler) ReserveAttachments(ctx context.Context, request *internalv1.ReserveAttachmentsRequest) (*internalv1.ReserveAttachmentsResponse, error) {
	items, err := h.module.Reserve(ctx, media.Reservation{
		ID: request.GetOperationId(), ChatID: request.GetChatId(), AuthorID: request.GetAuthorId(), AttachmentIDs: request.GetAttachmentIds(),
	})
	if err != nil {
		return nil, h.failure(ctx, err)
	}
	response := &internalv1.ReserveAttachmentsResponse{Attachments: make([]*v1.Attachment, 0, len(items))}
	for _, file := range items {
		response.Attachments = append(response.Attachments, view(file))
	}
	return response, nil
}

func (h *Handler) ResolveAttachmentReservation(ctx context.Context, request *internalv1.ResolveAttachmentReservationRequest) (*emptypb.Empty, error) {
	switch request.GetResolution() {
	case internalv1.AttachmentReservationResolution_ATTACHMENT_RESERVATION_RESOLUTION_CONFIRM:
		if err := h.module.Resolve(ctx, request.GetOperationId(), true); err != nil {
			return nil, h.failure(ctx, err)
		}
	case internalv1.AttachmentReservationResolution_ATTACHMENT_RESERVATION_RESOLUTION_RELEASE:
		if err := h.module.Resolve(ctx, request.GetOperationId(), false); err != nil {
			return nil, h.failure(ctx, err)
		}
	default:
		return nil, h.failure(ctx, media.ErrInvalid)
	}
	return &emptypb.Empty{}, nil
}

type ChatAccess struct {
	Client internalconnect.ChatInternalServiceClient
}

func (c ChatAccess) AllowsAttachment(ctx context.Context, actor, chatID, attachment string) (bool, error) {
	response, err := c.Client.CheckChatAccess(ctx, &internalv1.CheckChatAccessRequest{
		UserId: actor, ChatId: chatID, AttachmentId: &attachment,
	})
	if err != nil {
		return false, media.ErrUnavailable
	}
	return response.GetAllowed(), nil
}
