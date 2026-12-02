//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoloTeam/MoloTalk/backend/internal/chat"
	"github.com/MoloTeam/MoloTalk/backend/internal/chat/postgres"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/clock"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/idgen"
)

type fakeAttachmentMedia struct {
	offline atomic.Bool
}

func (*fakeAttachmentMedia) ReserveAttachments(_ context.Context, command chat.AttachmentCommand) ([]chat.MessageAttachment, error) {
	files := make([]chat.MessageAttachment, 0, len(command.AttachmentIDs))
	for _, id := range command.AttachmentIDs {
		files = append(files, chat.MessageAttachment{ID: id, Filename: "file.png", ContentType: "image/png", SizeBytes: 16})
	}
	return files, nil
}

func (m *fakeAttachmentMedia) ResolveReservation(_ context.Context, _ string, confirm bool) error {
	if confirm && m.offline.Load() {
		return chat.ErrDialogUnavailable
	}
	return nil
}

func TestAttachmentCommandRecoversAndRetainsIdentity(t *testing.T) {
	pool := messageDatabase(t)
	ctx := t.Context()
	cl := clock.NewManual(time.Unix(1795968000, 0))
	store := postgres.New(pool)
	media := &fakeAttachmentMedia{}
	media.offline.Store(true)
	var events atomic.Int32
	deps := chat.Deps{Texts: store, AttachmentCommands: store, Media: media, Access: store,
		Clock: cl, IDs: idgen.NewSystem(cl), Events: publication(func(context.Context, chat.Message) error {
			events.Add(1)
			return nil
		})}
	active := chat.New(deps)
	a, b := "01ARZ3NDEKTSV4RRFFQ69G5FA8", "01ARZ3NDEKTSV4RRFFQ69G5FA9"
	request := chat.SendTextCommand{ActorID: writer, ChatID: direct, ClientID: requestID, AttachmentIDs: []string{a, b}}
	items := make(chan chat.Message, 2)
	failures := make(chan error, 2)
	for range 2 {
		go func() {
			item, err := active.SendMessage(ctx, request)
			items <- item
			failures <- err
		}()
	}
	one, two := <-items, <-items
	firstErr, secondErr := <-failures, <-failures
	if firstErr != nil || secondErr != nil || one.ID == "" || one.ID != two.ID || one.AttachmentsLinked || two.AttachmentsLinked ||
		len(one.Attachments) != 2 || events.Load() != 1 {
		t.Fatalf("concurrent accepted commands: %+v / %+v, %v / %v, events=%d", one, two, firstErr, secondErr, events.Load())
	}
	if allowed, err := active.CheckChatAccess(ctx, reader, direct, &a); err != nil || allowed {
		t.Fatalf("pending ACL=%v, err=%v", allowed, err)
	}
	cl.Advance(10 * time.Second)
	media.offline.Store(false)
	restarted := chat.New(deps)
	if err := restarted.RecoverAttachments(ctx); err != nil {
		t.Fatal(err)
	}
	page, err := restarted.GetMessages(ctx, reader, chat.HistoryRequest{ChatID: direct})
	if err != nil || len(page.Messages) != 1 || page.Messages[0].ID != one.ID || !page.Messages[0].AttachmentsLinked ||
		page.Messages[0].Version != one.Version || len(page.Messages[0].Attachments) != 2 || page.Messages[0].Attachments[1].ID != b {
		t.Fatalf("recovered history: %+v, %v", page, err)
	}
	replayed, err := restarted.SendMessage(ctx, request)
	if err != nil || replayed.ID != one.ID || !replayed.AttachmentsLinked || events.Load() != 1 {
		t.Fatalf("replayed: %+v, %v, events=%d", replayed, err, events.Load())
	}
	request.AttachmentIDs = []string{b, a}
	if _, err := restarted.SendMessage(ctx, request); !errors.Is(err, chat.ErrMessageConflict) {
		t.Fatalf("changed file order: %v", err)
	}
	request.AttachmentIDs, request.Text = nil, "different text with the same key"
	if _, err := restarted.SendMessage(ctx, request); !errors.Is(err, chat.ErrMessageConflict) {
		t.Fatalf("text command reused file command key: %v", err)
	}
	if allowed, err := restarted.CheckChatAccess(ctx, reader, direct, &a); err != nil || !allowed {
		t.Fatalf("linked ACL=%v, err=%v", allowed, err)
	}
	if _, err := restarted.DeleteMessage(ctx, chat.MessageTarget{ActorID: writer, ChatID: direct, MessageID: one.ID}); err != nil {
		t.Fatal(err)
	}
	if allowed, err := restarted.CheckChatAccess(ctx, writer, direct, &a); err != nil || allowed {
		t.Fatalf("deleted ACL=%v, err=%v", allowed, err)
	}
}
