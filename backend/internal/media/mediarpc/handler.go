// Package mediarpc adapts the Media module to the existing public RPC contract.
package mediarpc

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
	"github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1/molotalkv1connect"
	"github.com/MoloTeam/MoloTalk/backend/internal/media"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/accesstoken"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/requestid"
)

type Handler struct {
	module *media.Module
	verify accesstoken.Verifier
	logger *slog.Logger
}

var _ molotalkv1connect.MediaServiceHandler = (*Handler)(nil)

func New(module *media.Module, verify accesstoken.Verifier, logger *slog.Logger) *Handler {
	return &Handler{module: module, verify: verify, logger: logger}
}

func (h *Handler) PrepareUpload(ctx context.Context, req *v1.PrepareUploadRequest) (*v1.PrepareUploadResponse, error) {
	actor, err := h.actor(ctx)
	if err != nil {
		return nil, err
	}
	purpose := ""
	switch req.GetPurpose() {
	case v1.AttachmentPurpose_ATTACHMENT_PURPOSE_AVATAR:
		purpose = media.AvatarPurpose
	case v1.AttachmentPurpose_ATTACHMENT_PURPOSE_MESSAGE_ATTACHMENT:
		purpose = media.MessagePurpose
	}
	upload, err := h.module.Prepare(ctx, actor, purpose, req.GetFilename(), req.GetContentType(), int(req.GetSizeBytes()))
	if err != nil {
		return nil, h.failure(ctx, err)
	}
	return &v1.PrepareUploadResponse{AttachmentId: upload.ID, UploadUrl: upload.URL,
		UploadExpiresAt: timestamppb.New(upload.ExpiresAt), RequiredHeaders: map[string]string{"Content-Type": req.GetContentType()}}, nil
}

func (h *Handler) CompleteUpload(ctx context.Context, req *v1.CompleteUploadRequest) (*v1.CompleteUploadResponse, error) {
	actor, err := h.actor(ctx)
	if err != nil {
		return nil, err
	}
	attachment, err := h.module.Complete(ctx, actor, req.GetAttachmentId())
	if err != nil {
		return nil, h.failure(ctx, err)
	}
	return &v1.CompleteUploadResponse{Attachment: view(attachment)}, nil
}

func (h *Handler) GetAttachment(ctx context.Context, req *v1.GetAttachmentRequest) (*v1.GetAttachmentResponse, error) {
	actor, err := h.actor(ctx)
	if err != nil {
		return nil, err
	}
	attachment, err := h.module.Get(ctx, actor, req.GetAttachmentId())
	if err != nil {
		return nil, h.failure(ctx, err)
	}
	return &v1.GetAttachmentResponse{Attachment: view(attachment)}, nil
}

func (h *Handler) GetDownloadURL(ctx context.Context, req *v1.GetDownloadURLRequest) (*v1.GetDownloadURLResponse, error) {
	actor, err := h.actor(ctx)
	if err != nil {
		return nil, err
	}
	link, err := h.module.Download(ctx, actor, req.GetAttachmentId(), req.GetThumbnail())
	if err != nil {
		return nil, h.failure(ctx, err)
	}
	return &v1.GetDownloadURLResponse{Url: link.URL, ExpiresAt: timestamppb.New(link.ExpiresAt)}, nil
}

func (h *Handler) actor(ctx context.Context) (string, error) {
	unauthenticated := connect.NewError(connect.CodeUnauthenticated, "authentication required")
	info, ok := connect.CallInfoForServerContext(ctx)
	if !ok {
		return "", unauthenticated
	}
	header := strings.Fields(info.RequestHeader().Get("Authorization"))
	if len(header) != 2 || !strings.EqualFold(header[0], "Bearer") {
		return "", unauthenticated
	}
	claims, err := h.verify(header[1])
	if err != nil || claims.UserID == "" {
		return "", unauthenticated
	}
	return claims.UserID, nil
}

func (h *Handler) failure(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, media.ErrInvalid):
		return connect.NewError(connect.CodeInvalidArgument, media.ErrInvalid.Error())
	case errors.Is(err, media.ErrState):
		return connect.NewError(connect.CodeFailedPrecondition, media.ErrState.Error())
	case errors.Is(err, media.ErrNotFound):
		return connect.NewError(connect.CodeNotFound, media.ErrNotFound.Error())
	case errors.Is(err, media.ErrUnsupported):
		return connect.NewError(connect.CodeUnimplemented, media.ErrUnsupported.Error())
	default:
		if h.logger != nil {
			id, _ := requestid.FromContext(ctx)
			h.logger.WarnContext(ctx, "media operation failed", "request_id", id, "reason", "media_unavailable")
		}
		return connect.NewError(connect.CodeUnavailable, media.ErrUnavailable.Error())
	}
}

func view(a media.Attachment) *v1.Attachment {
	status := v1.AttachmentStatus_ATTACHMENT_STATUS_PENDING
	switch a.Status {
	case media.Ready:
		status = v1.AttachmentStatus_ATTACHMENT_STATUS_READY
	case media.Rejected:
		status = v1.AttachmentStatus_ATTACHMENT_STATUS_REJECTED
	}
	purpose := v1.AttachmentPurpose_ATTACHMENT_PURPOSE_AVATAR
	if a.Purpose == media.MessagePurpose {
		purpose = v1.AttachmentPurpose_ATTACHMENT_PURPOSE_MESSAGE_ATTACHMENT
	}
	return &v1.Attachment{
		Id: a.ID, Purpose: purpose, Status: status,
		Filename: a.Filename, ContentType: a.ContentType, SizeBytes: int32(a.Size), HasThumbnail: a.ThumbnailKey != "",
	}
}
