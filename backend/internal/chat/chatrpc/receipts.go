package chatrpc

import (
	"context"

	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
	"github.com/MoloTeam/MoloTalk/backend/internal/chat"
)

func (h *DialogHandler) ConfirmDelivery(ctx context.Context, req *v1.ConfirmDeliveryRequest) (*emptypb.Empty, error) {
	actor, err := h.actor(ctx)
	if err != nil {
		return nil, err
	}
	if err := h.service.ConfirmDelivery(ctx, actor, req.GetChatId(), req.GetMessageIds()); err != nil {
		return nil, messageError(err)
	}
	return &emptypb.Empty{}, nil
}

func (h *DialogHandler) MarkRead(ctx context.Context, req *v1.MarkReadRequest) (*v1.MarkReadResponse, error) {
	actor, err := h.actor(ctx)
	if err != nil {
		return nil, err
	}
	state, err := h.service.MarkRead(ctx, actor, req.GetChatId(), req.GetMessageIds())
	if err != nil {
		return nil, messageError(err)
	}
	return &v1.MarkReadResponse{ReadState: readStateView(state)}, nil
}

func (h *DialogHandler) GetMessageReceipts(ctx context.Context, req *v1.GetMessageReceiptsRequest) (*v1.GetMessageReceiptsResponse, error) {
	actor, err := h.actor(ctx)
	if err != nil {
		return nil, err
	}
	details, err := h.service.GetMessageReceipts(ctx, chat.MessageTarget{
		ActorID: actor, ChatID: req.GetChatId(), MessageID: req.GetMessageId(),
	})
	if err != nil {
		return nil, messageError(err)
	}
	result := &v1.GetMessageReceiptsResponse{
		Summary: receiptSummaryView(details.Summary), Receipts: make([]*v1.Receipt, 0, len(details.Receipts)),
	}
	for _, entry := range details.Receipts {
		result.Receipts = append(result.Receipts, receiptView(entry))
	}
	return result, nil
}

func (h *DialogHandler) GetReadStates(ctx context.Context, _ *emptypb.Empty) (*v1.GetReadStatesResponse, error) {
	actor, err := h.actor(ctx)
	if err != nil {
		return nil, err
	}
	states, err := h.service.GetReadStates(ctx, actor)
	if err != nil {
		return nil, dialogError(err)
	}
	result := &v1.GetReadStatesResponse{States: make([]*v1.ReadState, 0, len(states))}
	for _, entry := range states {
		result.States = append(result.States, readStateView(entry))
	}
	return result, nil
}

func receiptSummaryView(summary chat.ReceiptSummary) *v1.ReceiptSummary {
	state := v1.ReceiptState_RECEIPT_STATE_ACCEPTED
	if summary.Recipients > 0 {
		if summary.Read == summary.Recipients {
			state = v1.ReceiptState_RECEIPT_STATE_READ
		} else if summary.Delivered == summary.Recipients {
			state = v1.ReceiptState_RECEIPT_STATE_DELIVERED
		}
	}
	return &v1.ReceiptSummary{RecipientCount: summary.Recipients, DeliveredCount: summary.Delivered,
		ReadCount: summary.Read, State: state}
}

func receiptView(entry chat.Receipt) *v1.Receipt {
	result := &v1.Receipt{MessageId: entry.MessageID, UserId: entry.AccountID}
	if entry.DeliveredAt != nil {
		result.DeliveredAt = timestamppb.New(*entry.DeliveredAt)
	}
	if entry.ReadAt != nil {
		result.ReadAt = timestamppb.New(*entry.ReadAt)
	}
	return result
}

func readStateView(state chat.ReadState) *v1.ReadState {
	return &v1.ReadState{ChatId: state.ChatID, LastReadMessageId: state.LastReadMessageID, UnreadCount: state.UnreadCount}
}
