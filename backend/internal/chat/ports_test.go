package chat_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MoloTeam/MoloTalk/backend/internal/chat"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/chooser"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/clock"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/idgen"
)

type chats struct{ err error }

func (f chats) CreateGroup(context.Context, chat.GroupCreation) (chat.Dialog, bool, error) {
	return chat.Dialog{}, false, f.err
}

type messages struct{ err error }

func (f messages) CreateOrGet(context.Context, chat.Message) (chat.Message, error) {
	return chat.Message{}, f.err
}

func (f messages) UpdateVersion(context.Context, chat.Message) error { return f.err }

func (f messages) SoftDelete(context.Context, string) error { return f.err }

func (f messages) ListRange(context.Context, string, int64, int64) ([]chat.Message, error) {
	return nil, f.err
}

type receipts struct{ err error }

func (f receipts) UpsertMonotonic(context.Context, chat.Acknowledgement) (chat.AckResult, error) {
	return chat.AckResult{}, f.err
}

func (f receipts) GetSummary(context.Context, chat.MessageTarget) (chat.ReceiptDetails, error) {
	return chat.ReceiptDetails{}, f.err
}

func (f receipts) GetReadStates(context.Context, string) ([]chat.ReadState, error) {
	return nil, f.err
}

type unitOfWork struct{ err error }

func (f unitOfWork) WithinGroup(context.Context, string, func(chat.GroupTransaction, chat.GroupState) error) error {
	return f.err
}

var (
	_ chat.GroupRepository   = chats{}
	_ chat.MessageRepository = messages{}
	_ chat.ReceiptRepository = receipts{}
	_ chat.GroupUnitOfWork   = unitOfWork{}
)

func TestChatPortsSeparateCompositionAndTransaction(t *testing.T) {
	t.Parallel()

	sentinel := errors.New("chat storage unavailable")
	module := chat.New(chat.Deps{
		Groups:     chats{err: sentinel},
		Messages:   messages{err: sentinel},
		Receipts:   receipts{err: sentinel},
		UnitOfWork: unitOfWork{err: sentinel},
		Chooser:    chooser.Fixed{Candidate: "bob"},
		Clock:      clock.NewManual(time.Unix(0, 0)),
		IDs:        idgen.NewSequence(),
	})

	if module == nil || module.Name() != "chat" {
		t.Fatal("module was not constructed")
	}

	ctx := context.Background()
	var repository chat.GroupRepository = chats{err: sentinel}
	if _, _, err := repository.CreateGroup(ctx, chat.GroupCreation{}); !errors.Is(err, sentinel) {
		t.Errorf("CreateGroup error = %v, want the port failure", err)
	}

	var transaction chat.GroupUnitOfWork = unitOfWork{err: sentinel}
	if err := transaction.WithinGroup(ctx, "chat", func(chat.GroupTransaction, chat.GroupState) error { return nil }); !errors.Is(err, sentinel) {
		t.Errorf("WithinGroup error = %v, want the port failure", err)
	}
}

func TestChatOwnsMessageAndReceiptPorts(t *testing.T) {
	t.Parallel()

	sentinel := errors.New("message storage unavailable")
	ctx := context.Background()

	var messagePort chat.MessageRepository = messages{err: sentinel}
	if err := messagePort.SoftDelete(ctx, "message"); !errors.Is(err, sentinel) {
		t.Errorf("SoftDelete error = %v, want the port failure", err)
	}

	var receiptPort chat.ReceiptRepository = receipts{err: sentinel}
	if _, err := receiptPort.GetSummary(ctx, chat.MessageTarget{MessageID: "message"}); !errors.Is(err, sentinel) {
		t.Errorf("GetSummary error = %v, want the port failure", err)
	}
}
