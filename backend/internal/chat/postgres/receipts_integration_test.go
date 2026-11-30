//go:build integration

package postgres_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/MoloTeam/MoloTalk/backend/internal/chat"
	"github.com/MoloTeam/MoloTalk/backend/internal/chat/postgres"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/clock"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/idgen"
)

type receiptPublication func(context.Context, string, time.Time, []chat.ReceiptEvent) error

func (publish receiptPublication) PublishReceipts(ctx context.Context, chatID string, at time.Time, batch []chat.ReceiptEvent) error {
	return publish(ctx, chatID, at, batch)
}

func TestAcknowledgementsSnapshotAndReadState(t *testing.T) {
	ctx := t.Context()
	pool := messageDatabase(t)
	store := postgres.New(pool)
	start := time.Unix(1795968000, 0).UTC()
	clk := clock.NewManual(start)
	var mu sync.Mutex
	var events []chat.ReceiptEvent
	var publications []time.Time
	module := chat.New(chat.Deps{Texts: store, Dialogs: store, Receipts: store, Access: store,
		CursorKey: bytes.Repeat([]byte{3}, 32), Clock: clk, IDs: idgen.NewSystem(clk),
		ReceiptEvents: receiptPublication(func(ctx context.Context, chatID string, at time.Time, batch []chat.ReceiptEvent) error {
			if chatID != group || len(batch) != 2 {
				t.Errorf("scope or size of receipt batch: chat=%q length=%d", chatID, len(batch))
			}
			for _, frame := range batch {
				if frame.Receipt == nil {
					continue
				}
				var persisted time.Time
				if err := pool.QueryRow(ctx, "SELECT delivered_at FROM message_receipts WHERE message_id=$1 AND user_id=$2",
					frame.MessageID, frame.RecipientID).Scan(&persisted); err != nil || !persisted.Equal(*frame.Receipt.DeliveredAt) {
					t.Errorf("publication precedes commit: %v", err)
				}
			}
			mu.Lock()
			events = append(events, batch...)
			publications = append(publications, at)
			mu.Unlock()
			return errors.New("broker offline")
		})})
	send := func(chatID, clientID string) chat.Message {
		t.Helper()
		sent, err := module.SendMessage(ctx, chat.SendTextCommand{ActorID: writer, ChatID: chatID, ClientID: clientID, Text: "text"})
		if err != nil {
			t.Fatal(err)
		}
		return sent
	}
	first := send(group, requestID)
	second := send(group, reader)
	foreign := send(direct, requestID)
	missing := group
	if first.ReceiptSummary == nil || *first.ReceiptSummary != (chat.ReceiptSummary{Recipients: 2}) {
		t.Fatalf("initial group summary: %+v", first.ReceiptSummary)
	}
	for _, example := range []struct {
		actor string
		ids   []string
		want  error
	}{
		{reader, nil, chat.ErrInvalidMessageInput},
		{reader, []string{"not-ulid"}, chat.ErrInvalidMessageInput},
		{reader, []string{foreign.ID, missing}, chat.ErrNoReceipts},
		{writer, []string{first.ID}, chat.ErrNoReceipts},
	} {
		if err := module.ConfirmDelivery(ctx, example.actor, group, example.ids); !errors.Is(err, example.want) {
			t.Fatalf("ConfirmDelivery(%s, %v) = %v, want %v", example.actor, example.ids, err, example.want)
		}
	}
	get := func(actor, messageID string) chat.ReceiptDetails {
		t.Helper()
		details, err := module.GetMessageReceipts(ctx, chat.MessageTarget{ActorID: actor, ChatID: group, MessageID: messageID})
		if err != nil {
			t.Fatal(err)
		}
		return details
	}
	original := get(writer, second.ID)
	if len(original.Receipts) != 2 || original.Receipts[0].DeliveredAt != nil || original.Receipts[0].ReadAt != nil {
		t.Fatalf("unconfirmed times: %+v", original)
	}
	parallel := make(chan error, 4)
	for range 4 {
		go func() {
			state, err := module.MarkRead(ctx, reader, group, []string{second.ID, foreign.ID, second.ID, missing})
			if err == nil && (state.ChatID != group || state.LastReadMessageID == nil || *state.LastReadMessageID != second.ID || state.UnreadCount != 1) {
				err = fmt.Errorf("wrong state after reading second ID: %+v", state)
			}
			parallel <- err
		}()
	}
	for range 4 {
		if err := <-parallel; err != nil {
			t.Fatal(err)
		}
	}
	clk.Advance(time.Second)
	if err := module.ConfirmDelivery(ctx, reader, group, []string{second.ID}); err != nil {
		t.Fatal(err)
	}
	if err := module.ConfirmDelivery(ctx, outsider, group, []string{second.ID}); err != nil {
		t.Fatal(err)
	}
	partial := get(writer, second.ID)
	if partial.Summary != (chat.ReceiptSummary{Recipients: 2, Delivered: 2, Read: 1}) {
		t.Fatalf("partial summary: %+v", partial.Summary)
	}
	clk.Advance(time.Second)
	if _, err := module.MarkRead(ctx, outsider, group, []string{second.ID}); err != nil {
		t.Fatal(err)
	}
	full := get(writer, second.ID)
	if full.Summary != (chat.ReceiptSummary{Recipients: 2, Delivered: 2, Read: 2}) ||
		!full.Receipts[0].DeliveredAt.Equal(start) || !full.Receipts[0].ReadAt.Equal(start) ||
		!full.Receipts[1].DeliveredAt.Equal(start.Add(time.Second)) || !full.Receipts[1].ReadAt.Equal(start.Add(2*time.Second)) {
		t.Fatalf("initial times changed: %+v", full)
	}
	if _, err := module.GetMessageReceipts(ctx, chat.MessageTarget{ActorID: reader, ChatID: group, MessageID: second.ID}); !errors.Is(err, chat.ErrMessageAuthor) {
		t.Fatalf("reader can see group receipts: %v", err)
	}
	for _, actor := range []string{writer, reader} {
		page, err := module.GetMessages(ctx, actor, chat.HistoryRequest{ChatID: group})
		if err != nil || len(page.Messages) != 2 {
			t.Fatalf("history for %s: %+v %v", actor, page, err)
		}
		summary := page.Messages[1].ReceiptSummary
		if actor == writer && (summary == nil || *summary != full.Summary) || actor == reader && summary != nil {
			t.Fatalf("history summary for %s: %+v", actor, summary)
		}
	}
	if _, err := module.DeleteMessage(ctx, chat.MessageTarget{ActorID: writer, ChatID: group, MessageID: first.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "DELETE FROM channel_members WHERE channel_id=$1 AND user_id=$2", group, outsider); err != nil {
		t.Fatal(err)
	}
	if err := module.ConfirmDelivery(ctx, outsider, group, []string{second.ID}); !errors.Is(err, chat.ErrDialogNotFound) {
		t.Fatalf("former recipient: %v", err)
	}
	third := send(group, outsider)
	if _, err := pool.Exec(ctx, "INSERT INTO channel_members(channel_id,user_id,joined_at) VALUES($1,$2,now())", group, outsider); err != nil {
		t.Fatal(err)
	}
	if _, err := module.MarkRead(ctx, outsider, group, []string{third.ID}); !errors.Is(err, chat.ErrNoReceipts) {
		t.Fatalf("new member ACK: %v", err)
	}
	checkUnread := func(actor string, want int32) {
		t.Helper()
		card, err := module.GetChat(ctx, actor, group)
		states, statesErr := module.GetReadStates(ctx, actor)
		ready, readyErr := module.GetUserChatIds(ctx, actor)
		dialogs, dialogErr := module.ListChats(ctx, actor, nil, "")
		if err != nil || statesErr != nil || readyErr != nil || dialogErr != nil || card.UnreadCount != want ||
			!reflect.DeepEqual(states, ready) {
			t.Fatalf("snapshot disagreement: card=%+v states=%v ready=%v errors=%v/%v/%v/%v", card, states, ready, err, statesErr, readyErr, dialogErr)
		}
		for _, state := range states {
			if state.ChatID == group && state.UnreadCount != want {
				t.Fatalf("wrong state: %+v", state)
			}
		}
		for _, dialog := range dialogs.Dialogs {
			if dialog.ID == group && dialog.UnreadCount != want {
				t.Fatalf("wrong unread in list: %+v", dialog)
			}
		}
	}
	checkUnread(reader, 1)
	checkUnread(outsider, 0)
	if details := get(writer, second.ID); !reflect.DeepEqual(full, details) {
		t.Fatalf("group composition changed original receipts: %+v", details)
	}
	if _, err := pool.Exec(ctx, "DELETE FROM channel_members WHERE channel_id=$1 AND user_id<>$2", group, writer); err != nil {
		t.Fatal(err)
	}
	empty := send(group, direct)
	if details := get(writer, empty.ID); len(details.Receipts) != 0 || details.Summary != (chat.ReceiptSummary{}) {
		t.Fatalf("empty audience: %+v", details)
	}

	if len(publications) != 3 || len(events) != 6 {
		t.Fatalf("unexpected publication count: %d batches, %d frames", len(publications), len(events))
	}
	seen := make(map[string]bool)
	for i := 0; i < len(events); i += 2 {
		summary, receipt := events[i], events[i+1]
		if summary.RecipientID != writer || summary.Summary == nil || summary.Receipt != nil ||
			receipt.RecipientID == writer || receipt.Receipt == nil || receipt.Summary != nil ||
			receipt.Receipt.AccountID != receipt.RecipientID || summary.MessageID != second.ID || receipt.MessageID != second.ID {
			t.Fatalf("unexpected event audience: %+v / %+v", summary, receipt)
		}
		for _, id := range []string{summary.ID, receipt.ID} {
			if len(id) != 26 || seen[id] {
				t.Fatalf("event id reused or invalid: %q", id)
			}
			seen[id] = true
		}
	}
}

func TestAcknowledgementBatchLimit(t *testing.T) {
	ctx := t.Context()
	pool := messageDatabase(t)
	store := postgres.New(pool)
	module := chat.New(chat.Deps{Receipts: store, Clock: clock.NewManual(time.Unix(1795968000, 0))})
	ids := make([]string, 101)
	for i := range ids {
		ids[i] = fmt.Sprintf("01ARZ3NDEKTSV4RRFFQ69G5%03d", i)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO messages(id,channel_id,author_id,client_message_id,text,revision,created_at,request_hash)
		SELECT id::ulid,$2,$3,id::ulid,'batch',1,now(),'fixture' FROM unnest($1::text[]) id`, ids, direct, writer); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO message_receipts(message_id,user_id) SELECT id::ulid,$2 FROM unnest($1::text[]) id`, ids, reader); err != nil {
		t.Fatal(err)
	}
	if err := module.ConfirmDelivery(ctx, reader, direct, ids); !errors.Is(err, chat.ErrInvalidMessageInput) {
		t.Fatalf("101 receipts accepted: %v", err)
	}
	state, err := module.MarkRead(ctx, reader, direct, ids[1:])
	if err != nil || state.UnreadCount != 1 || state.LastReadMessageID == nil || *state.LastReadMessageID != ids[100] {
		t.Fatalf("100-item batch inferred skipped ID or missed an ACK: %+v %v", state, err)
	}
}
