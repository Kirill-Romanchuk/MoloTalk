//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/MoloTeam/MoloTalk/backend/internal/chat"
)

type mutationPublication func(context.Context, chat.MessageEvent) error

func (publish mutationPublication) PublishMessage(ctx context.Context, event chat.MessageEvent) error {
	return publish(ctx, event)
}

func textPointer(text string) *string { return &text }

func TestMessageEditChecksAccessAndSerializesRevisions(t *testing.T) {
	ctx := t.Context()
	pool := messageDatabase(t)
	var mu sync.Mutex
	var events []chat.MessageEvent
	module := textModule(pool, mutationPublication(func(ctx context.Context, event chat.MessageEvent) error {
		var revision int
		if err := pool.QueryRow(ctx, "SELECT revision FROM messages WHERE id=$1", event.Message.ID).Scan(&revision); err != nil ||
			revision != event.Message.Version {
			t.Errorf("event published before commit: kind=%s revision=%d db=%d err=%v", event.Kind, event.Message.Version, revision, err)
		}
		mu.Lock()
		defer mu.Unlock()
		events = append(events, event)
		return errors.New("broker offline")
	}))
	command := chat.SendTextCommand{ActorID: writer, ChatID: direct, ClientID: requestID, Text: "initial"}
	sent, err := module.SendMessage(ctx, command)
	if err != nil {
		t.Fatal(err)
	}
	target := chat.MessageTarget{ActorID: writer, ChatID: direct, MessageID: sent.ID}
	for _, example := range []struct {
		name   string
		target chat.MessageTarget
		want   error
	}{
		{"member other than author", chat.MessageTarget{ActorID: reader, ChatID: direct, MessageID: sent.ID}, chat.ErrMessageAuthor},
		{"non-member", chat.MessageTarget{ActorID: outsider, ChatID: direct, MessageID: sent.ID}, chat.ErrDialogNotFound},
		{"wrong chat", chat.MessageTarget{ActorID: writer, ChatID: group, MessageID: sent.ID}, chat.ErrDialogNotFound},
		{"missing message", chat.MessageTarget{ActorID: writer, ChatID: direct, MessageID: requestID}, chat.ErrDialogNotFound},
	} {
		t.Run(example.name, func(t *testing.T) {
			if _, err := module.EditMessage(ctx, chat.TextEdit{MessageTarget: example.target, ExpectedRevision: 2}); !errors.Is(err, example.want) {
				t.Fatalf("edit: got %v, want %v", err, example.want)
			}
			if _, err := module.DeleteMessage(ctx, example.target); !errors.Is(err, example.want) {
				t.Fatalf("delete: got %v, want %v", err, example.want)
			}
		})
	}
	for _, text := range []*string{nil, &command.Text} {
		unchanged, err := module.EditMessage(ctx, chat.TextEdit{MessageTarget: target, ExpectedRevision: 1, Text: text})
		if err != nil || unchanged.Version != 1 || unchanged.EditedAt != nil || unchanged.Body != command.Text {
			t.Fatalf("no-op changed message: %+v, %v", unchanged, err)
		}
	}
	for _, text := range []string{" \u2003\t", strings.Repeat("😺", 4097), "null\x00character"} {
		if _, err := module.EditMessage(ctx, chat.TextEdit{MessageTarget: target, ExpectedRevision: 1, Text: &text}); !errors.Is(err, chat.ErrInvalidMessageInput) {
			t.Fatalf("invalid edit: size=%d, err=%v", len(text), err)
		}
	}

	type result struct {
		message chat.Message
		err     error
	}
	writes := make(chan result, 2)
	start := make(chan struct{})
	for _, suffix := range []string{"a", "b"} {
		go func() {
			<-start
			text := strings.Repeat("😺", 4095) + suffix
			message, err := module.EditMessage(ctx, chat.TextEdit{MessageTarget: target, ExpectedRevision: 1, Text: &text})
			writes <- result{message, err}
		}()
	}
	close(start)
	win, lose := <-writes, <-writes
	if win.err != nil {
		win, lose = lose, win
	}
	if win.err != nil || win.message.Version != 2 || win.message.EditedAt == nil || !errors.Is(lose.err, chat.ErrMessageRevision) {
		t.Fatalf("competing edits: rev=%d edited=%v winner=%v loser=%v", win.message.Version, win.message.EditedAt, win.err, lose.err)
	}
	if _, err := module.EditMessage(ctx, chat.TextEdit{MessageTarget: target, ExpectedRevision: 1}); !errors.Is(err, chat.ErrMessageRevision) {
		t.Fatalf("stale no-op: %v", err)
	}
	before, err := module.SendMessage(ctx, command)
	if err != nil || before.ID != sent.ID || before.Version != 2 || before.Body != win.message.Body {
		t.Fatalf("idempotent send after edit: id=%q rev=%d err=%v", before.ID, before.Version, err)
	}
	if _, err := pool.Exec(ctx, "DELETE FROM channel_members WHERE channel_id=$1 AND user_id=$2", direct, writer); err != nil {
		t.Fatal(err)
	}
	if _, err := module.EditMessage(ctx, chat.TextEdit{MessageTarget: target, ExpectedRevision: 2, Text: textPointer("out")}); !errors.Is(err, chat.ErrDialogNotFound) {
		t.Fatalf("former member edit: %v", err)
	}
	if _, err := module.DeleteMessage(ctx, target); !errors.Is(err, chat.ErrDialogNotFound) {
		t.Fatalf("former member delete: %v", err)
	}
	if len(events) != 2 || events[0].Kind != chat.MessageCreated || events[1].Kind != chat.MessageUpdated ||
		events[0].ID == events[1].ID || len(events[1].ID) != 26 || !events[1].At.Equal(*win.message.EditedAt) {
		t.Fatalf("unexpected publications: %d", len(events))
	}
}

func TestMessageDeleteWinsFinalStateAndKeepsOriginalSend(t *testing.T) {
	ctx := t.Context()
	pool := messageDatabase(t)
	events := make(chan chat.MessageEvent, 5)
	module := textModule(pool, mutationPublication(func(_ context.Context, event chat.MessageEvent) error {
		events <- event
		return nil
	}))
	command := chat.SendTextCommand{ActorID: writer, ChatID: direct, ClientID: requestID, Text: "initial"}
	sent, err := module.SendMessage(ctx, command)
	if err != nil {
		t.Fatal(err)
	}
	target := chat.MessageTarget{ActorID: writer, ChatID: direct, MessageID: sent.ID}
	// Exercise the final valid revision even when the edit and deletion race.
	if _, err := pool.Exec(ctx, "UPDATE messages SET revision=$2 WHERE id=$1", sent.ID, int32(math.MaxInt32-2)); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	edited := make(chan error, 1)
	go func() {
		<-start
		_, err := module.EditMessage(ctx, chat.TextEdit{MessageTarget: target, ExpectedRevision: math.MaxInt32 - 2, Text: textPointer("racing edit")})
		edited <- err
	}()
	close(start)
	deleted, err := module.DeleteMessage(ctx, target)
	editErr := <-edited
	wantRevision := math.MaxInt32
	wantEvents := 3
	if errors.Is(editErr, chat.ErrMessageDeleted) {
		wantRevision--
		wantEvents--
	} else if editErr != nil {
		t.Fatalf("unexpected losing edit: %v", editErr)
	}
	if err != nil || deleted.Version != wantRevision || deleted.DeletedAt == nil || deleted.Body != "" {
		t.Fatalf("delete: %+v err=%v", deleted, err)
	}
	if _, err := module.EditMessage(ctx, chat.TextEdit{MessageTarget: target, ExpectedRevision: 1}); !errors.Is(err, chat.ErrMessageDeleted) {
		t.Fatalf("deleted state must outrank revision: %v", err)
	}
	again, err := module.DeleteMessage(ctx, target)
	if err != nil || again.Version != deleted.Version || !again.DeletedAt.Equal(*deleted.DeletedAt) {
		t.Fatalf("repeated delete: %+v err=%v", again, err)
	}
	retry, err := module.SendMessage(ctx, command)
	if err != nil || retry.ID != sent.ID || retry.ClientID != sent.ClientID || retry.Version != deleted.Version ||
		retry.DeletedAt == nil || retry.Body != "" {
		t.Fatalf("repeat send returned wrong tombstone: %+v err=%v", retry, err)
	}
	page, err := module.GetMessages(ctx, reader, chat.HistoryRequest{ChatID: direct})
	if err != nil || len(page.Messages) != 1 || page.Messages[0].DeletedAt == nil || page.Messages[0].Body != "" {
		t.Fatalf("history does not contain a safe tombstone: %+v err=%v", page, err)
	}
	close(events)
	seen := make(map[string]bool)
	deletions := 0
	for event := range events {
		if event.ID == "" || seen[event.ID] {
			t.Fatalf("duplicate/empty event ID: %q", event.ID)
		}
		seen[event.ID] = true
		if event.Kind == chat.MessageDeleted {
			deletions++
			if event.Message.Body != "" || event.Message.Version != deleted.Version || !event.At.Equal(*deleted.DeletedAt) {
				t.Fatalf("unexpected deletion event: %+v", event)
			}
		}
	}
	if deletions != 1 || len(seen) != wantEvents {
		t.Fatalf("unexpected publications: %d events, %d deletions", len(seen), deletions)
	}
}

func TestEditAndDeleteAtRevisionLimit(t *testing.T) {
	ctx := t.Context()
	pool := messageDatabase(t)
	module := textModule(pool, nil)
	sent, err := module.SendMessage(ctx, chat.SendTextCommand{ActorID: writer, ChatID: direct, ClientID: requestID, Text: "at limit"})
	if err != nil {
		t.Fatal(err)
	}
	target := chat.MessageTarget{ActorID: writer, ChatID: direct, MessageID: sent.ID}
	seed := func(statement string) {
		t.Helper()
		if _, err := pool.Exec(ctx, statement, sent.ID, int32(math.MaxInt32-1)); err != nil {
			t.Fatal(err)
		}
	}
	seed("UPDATE messages SET revision=$2 WHERE id=$1")
	edit := chat.TextEdit{MessageTarget: target, ExpectedRevision: math.MaxInt32 - 1, Text: textPointer("last edit")}
	latest, err := module.EditMessage(ctx, edit)
	if err != nil || latest.Version != math.MaxInt32 {
		t.Fatalf("last revision edit: %+v err=%v", latest, err)
	}
	edit.ExpectedRevision, edit.Text = math.MaxInt32, textPointer("overflow")
	if _, err := module.EditMessage(ctx, edit); !errors.Is(err, chat.ErrRevisionLimit) {
		t.Fatalf("overflow edit: %v", err)
	}
	if _, err := module.DeleteMessage(ctx, target); !errors.Is(err, chat.ErrRevisionLimit) {
		t.Fatalf("overflow delete: %v", err)
	}
	edit.Text = nil
	unchanged, err := module.EditMessage(ctx, edit)
	if err != nil || unchanged.Version != latest.Version || unchanged.DeletedAt != nil || unchanged.Body != latest.Body {
		t.Fatalf("overflow changed stored state: %+v err=%v", unchanged, err)
	}
	seed("UPDATE messages SET revision=$2 WHERE id=$1")
	for range 2 {
		marker, err := module.DeleteMessage(ctx, target)
		if err != nil || marker.Version != math.MaxInt32 || marker.DeletedAt == nil {
			t.Fatalf("delete at last revision (including repeat): %+v err=%v", marker, err)
		}
	}
}

func TestBlankEditAndDeletionWithLinkedAttachment(t *testing.T) {
	ctx := t.Context()
	pool := messageDatabase(t)
	module := textModule(pool, nil)
	sent, err := module.SendMessage(ctx, chat.SendTextCommand{ActorID: writer, ChatID: direct, ClientID: requestID, Text: "attachment caption"})
	if err != nil {
		t.Fatal(err)
	}
	const attachment = "01ARZ3NDEKTSV4RRFFQ69G5FA8"
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO attachments(id,uploader_id,purpose,status,object_key,filename,content_type,size_bytes,created_at,upload_expires_at)
		VALUES ($1,$2,'MESSAGE_ATTACHMENT','READY','test-object','image.png','image/png',10,now(),now())`, attachment, writer)
	exec("UPDATE messages SET attachment_ids=ARRAY[$2::varchar] WHERE id=$1", sent.ID, attachment)
	target := chat.MessageTarget{ActorID: writer, ChatID: direct, MessageID: sent.ID}
	clear := chat.TextEdit{MessageTarget: target, ExpectedRevision: 1, Text: textPointer(" \u2003")}
	checkRejected := func() {
		t.Helper()
		if _, err := module.EditMessage(ctx, clear); !errors.Is(err, chat.ErrInvalidMessageInput) {
			t.Fatalf("blank edit accepted without a valid attachment: %v", err)
		}
	}
	checkRejected()
	exec(`INSERT INTO chat_attachment_commands
		(id, channel_id, author_id, client_message_id, request_hash, body, attachment_ids, state, message_id, metadata, next_attempt_at)
		SELECT id, channel_id, author_id, client_message_id, request_hash, text, attachment_ids, 'ACCEPTED', id,
			'[{"Filename":"image.png","ContentType":"image/png","SizeBytes":10}]', now()
		FROM messages WHERE id=$1`, sent.ID)
	checkRejected()
	exec("UPDATE attachments SET channel_id=$2,linked_at=now() WHERE id=$1", attachment, direct)
	exec("UPDATE chat_attachment_commands SET state='LINKED' WHERE message_id=$1", sent.ID)
	edited, err := module.EditMessage(ctx, clear)
	if err != nil || edited.Body != "" || edited.Version != 2 || edited.EditedAt == nil {
		t.Fatalf("clear with valid attachment: %+v err=%v", edited, err)
	}
	var attached []string
	if err := pool.QueryRow(ctx, "SELECT attachment_ids FROM messages WHERE id=$1", sent.ID).Scan(&attached); err != nil ||
		!slices.Equal(attached, []string{attachment}) {
		t.Fatalf("editing changed attachment IDs: %v err=%v", attached, err)
	}
	// The message may be deleted before or after linking finishes.
	for _, linkedFirst := range []bool{true, false} {
		if !linkedFirst {
			exec("UPDATE messages SET deleted_at=NULL, text='caption', attachment_ids='{}' WHERE id=$1", sent.ID)
			exec("UPDATE attachments SET channel_id=NULL,linked_at=NULL WHERE id=$1", attachment)
			exec("UPDATE chat_attachment_commands SET state='ACCEPTED' WHERE message_id=$1", sent.ID)
		}
		if _, err := module.DeleteMessage(ctx, target); err != nil {
			t.Fatal(err)
		}
		if !linkedFirst {
			exec("UPDATE attachments SET channel_id=$2,linked_at=now() WHERE id=$1", attachment, direct)
			exec("UPDATE messages SET attachment_ids=ARRAY[$2::varchar] WHERE id=$1", sent.ID, attachment)
			exec("UPDATE chat_attachment_commands SET state='LINKED' WHERE message_id=$1", sent.ID)
		}
		page, err := module.GetMessages(ctx, reader, chat.HistoryRequest{ChatID: direct})
		if err != nil || len(page.Messages) != 1 || page.Messages[0].DeletedAt == nil || page.Messages[0].Body != "" ||
			len(page.Messages[0].Attachments) != 0 || page.Messages[0].AttachmentsLinked {
			t.Fatalf("linked before delete=%v: page=%+v err=%v", linkedFirst, page, err)
		}
	}
}
