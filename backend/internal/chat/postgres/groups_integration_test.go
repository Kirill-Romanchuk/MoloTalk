//go:build integration

package postgres_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/MoloTeam/MoloTalk/backend/internal/chat"
	"github.com/MoloTeam/MoloTalk/backend/internal/chat/postgres"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/chooser"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/clock"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/idgen"
)

type groupPublication func(context.Context, chat.GroupEvent) error

func (publish groupPublication) PublishGroup(ctx context.Context, event chat.GroupEvent) error {
	return publish(ctx, event)
}

func groupModule(pool *pgxpool.Pool, events chat.GroupEvents) *chat.Module {
	store := postgres.New(pool)
	clk := clock.NewManual(time.Unix(1795968000, 0))
	return chat.New(chat.Deps{
		Dialogs: store, Access: store, Texts: store, Receipts: store, Groups: store, UnitOfWork: store,
		GroupEvents: events, Chooser: chooser.Fixed{Candidate: reader},
		Clock: clk, IDs: idgen.NewSystem(clk), CursorKey: bytes.Repeat([]byte{3}, 32),
	})
}

func TestGroupCreationRolesAndRevocation(t *testing.T) {
	pool := messageDatabase(t)
	ctx := t.Context()
	var events []chat.GroupEvent
	module := groupModule(pool, groupPublication(func(ctx context.Context, event chat.GroupEvent) error {
		var count int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM channels WHERE id=$1", event.ChatID).Scan(&count); err != nil || count != 1 {
			t.Errorf("published before commit: count=%d err=%v", count, err)
		}
		if event.FormerMemberID != "" {
			var exists bool
			err := pool.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM channel_members WHERE channel_id=$1 AND user_id=$2)",
				event.ChatID, event.FormerMemberID).Scan(&exists)
			if err != nil || exists {
				t.Errorf("published removal before commit: exists=%t err=%v", exists, err)
			}
		}
		events = append(events, event)
		return nil
	}))
	command := chat.CreateGroupCommand{ActorID: writer, RequestID: requestID, Name: "Группа", MemberIDs: []string{reader, writer, reader}}
	invalid := command
	invalid.Name = " \t"
	if _, err := module.CreateGroupChat(ctx, invalid); !errors.Is(err, chat.ErrInvalidDialogInput) {
		t.Fatalf("blank name: %v", err)
	}
	invalid = command
	invalid.MemberIDs = []string{reader, requestID}
	if _, err := module.CreateGroupChat(ctx, invalid); !errors.Is(err, chat.ErrDialogNotFound) {
		t.Fatalf("unknown user: %v", err)
	}
	created, err := module.CreateGroupChat(ctx, command)
	if err != nil || len(created.Members) != 2 || created.OwnerID == nil || *created.OwnerID != writer {
		t.Fatalf("created=%+v err=%v", created, err)
	}
	command.MemberIDs = []string{reader}
	if repeated, err := module.CreateGroupChat(ctx, command); err != nil || repeated.ID != created.ID || len(events) != 1 {
		t.Fatalf("replayed=%+v events=%d err=%v", repeated, len(events), err)
	}
	conflict := command
	conflict.Name = "Другая группа"
	if _, err := module.CreateGroupChat(ctx, conflict); !errors.Is(err, chat.ErrGroupConflict) {
		t.Fatalf("changed command: %v", err)
	}
	if _, err := module.LeaveGroup(ctx, direct, writer); !errors.Is(err, chat.ErrGroupRequired) {
		t.Fatalf("leave direct: %v", err)
	}
	if _, err := module.AddGroupMember(ctx, created.ID, reader, outsider); !errors.Is(err, chat.ErrGroupForbidden) {
		t.Fatalf("member invited someone: %v", err)
	}
	if _, err := module.SetGroupMemberRole(ctx, created.ID, writer, reader, chat.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if _, err := module.AddGroupMember(ctx, created.ID, reader, outsider); err != nil {
		t.Fatal(err)
	}
	if _, err := module.SetGroupMemberRole(ctx, created.ID, reader, outsider, chat.RoleAdmin); !errors.Is(err, chat.ErrGroupForbidden) {
		t.Fatalf("admin changed role: %v", err)
	}
	if _, err := module.SetGroupMemberRole(ctx, created.ID, writer, writer, chat.RoleMember); !errors.Is(err, chat.ErrInvalidDialogInput) {
		t.Fatalf("owner changed own role: %v", err)
	}
	if _, err := module.SetGroupMemberRole(ctx, created.ID, writer, outsider, chat.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if _, err := module.RemoveGroupMember(ctx, created.ID, reader, outsider); !errors.Is(err, chat.ErrGroupForbidden) {
		t.Fatalf("admin excluded admin: %v", err)
	}
	if _, err := module.SetGroupMemberRole(ctx, created.ID, writer, outsider, chat.RoleMember); err != nil {
		t.Fatal(err)
	}
	if _, err := module.RemoveGroupMember(ctx, created.ID, reader, writer); !errors.Is(err, chat.ErrGroupForbidden) {
		t.Fatalf("admin excluded owner: %v", err)
	}
	msg, err := module.SendMessage(ctx, chat.SendTextCommand{ActorID: outsider, ChatID: created.ID, ClientID: requestID, Text: "До исключения"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := module.RemoveGroupMember(ctx, created.ID, reader, outsider); err != nil {
		t.Fatal(err)
	}
	if allowed, err := module.CheckChatAccess(ctx, outsider, created.ID, nil); err != nil || allowed {
		t.Fatalf("access=%t err=%v", allowed, err)
	}
	target := chat.MessageTarget{ActorID: outsider, ChatID: created.ID, MessageID: msg.ID}
	if _, err := module.GetMessageReceipts(ctx, target); !errors.Is(err, chat.ErrDialogNotFound) {
		t.Fatalf("receipts after removal: %v", err)
	}
	if _, err := module.GetMessages(ctx, outsider, chat.HistoryRequest{ChatID: created.ID}); !errors.Is(err, chat.ErrDialogNotFound) {
		t.Fatalf("history after removal: %v", err)
	}
	if exit, err := module.LeaveGroup(ctx, created.ID, writer); err != nil || exit.Closed || exit.NewOwnerID == nil || *exit.NewOwnerID != reader {
		t.Fatalf("owner departure=%+v err=%v", exit, err)
	}
	if _, err := module.CreateGroupChat(ctx, command); !errors.Is(err, chat.ErrDialogNotFound) {
		t.Fatalf("creation replay exposed group: %v", err)
	}
	if exit, err := module.LeaveGroup(ctx, created.ID, reader); err != nil || !exit.Closed || exit.NewOwnerID != nil {
		t.Fatalf("last departure=%+v err=%v", exit, err)
	}
	var persisted int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM messages WHERE channel_id=$1", created.ID).Scan(&persisted); err != nil || persisted != 1 {
		t.Fatalf("retained messages=%d err=%v", persisted, err)
	}
	if last := events[len(events)-1]; last.FormerMemberID != reader || last.Dialog != nil {
		t.Fatalf("unexpected final publication: %+v", last)
	}
}

func TestGroupOwnerLeavesWithoutAdmin(t *testing.T) {
	pool := messageDatabase(t)
	module := groupModule(pool, nil)
	ctx := t.Context()
	dialog, err := module.CreateGroupChat(ctx, chat.CreateGroupCommand{
		ActorID: writer, RequestID: requestID, Name: "Без администратора", MemberIDs: []string{outsider, reader},
	})
	if err != nil {
		t.Fatal(err)
	}
	exit, err := module.LeaveGroup(ctx, dialog.ID, writer)
	if err != nil || exit.Closed || exit.NewOwnerID == nil || *exit.NewOwnerID != reader {
		t.Fatalf("chooser result=%+v err=%v", exit, err)
	}
	updated, err := module.GetChat(ctx, reader, dialog.ID)
	if err != nil || len(updated.Members) != 2 || updated.OwnerID == nil || *updated.OwnerID != reader {
		t.Fatalf("updated group=%+v err=%v", updated, err)
	}
}

func TestGroupMemberLimitSerializesWithSend(t *testing.T) {
	pool := messageDatabase(t)
	module := groupModule(pool, nil)
	ctx := t.Context()
	ids := idgen.NewSystem(clock.NewManual(time.Unix(1795968000, 0)))
	members := make([]string, 100)
	for i := range members {
		id, err := ids.NewID()
		if err != nil {
			t.Fatal(err)
		}
		members[i] = id.String()
		username := fmt.Sprintf("group_user_%d", i)
		if _, err := pool.Exec(ctx, "INSERT INTO users (id, username, email, display_name, created_at) VALUES ($1,$2,$3,$2,now())",
			id.String(), username, username+"@example.test"); err != nil {
			t.Fatal(err)
		}
	}
	command := chat.CreateGroupCommand{ActorID: writer, Name: "Состав", RequestID: requestID, MemberIDs: members}
	if _, err := module.CreateGroupChat(ctx, command); !errors.Is(err, chat.ErrGroupFull) {
		t.Fatalf("101 at creation: %v", err)
	}
	command.MemberIDs = members[:98]
	created, err := module.CreateGroupChat(ctx, command)
	if err != nil || len(created.Members) != 99 {
		t.Fatalf("initial members=%d err=%v", len(created.Members), err)
	}

	type result struct {
		target string
		count  int
		err    error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for _, target := range members[98:] {
		go func() {
			<-start
			d, err := module.AddGroupMember(ctx, created.ID, writer, target)
			results <- result{target: target, count: len(d.Members), err: err}
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first.err != nil {
		first, second = second, first
	}
	if first.err != nil || first.count != 100 || !errors.Is(second.err, chat.ErrGroupFull) {
		t.Fatalf("concurrent adds: %+v %+v", first, second)
	}
	if repeated, err := module.AddGroupMember(ctx, created.ID, writer, first.target); err != nil || len(repeated.Members) != 100 {
		t.Fatalf("repeat at limit: members=%d err=%v", len(repeated.Members), err)
	}

	// Either the send commits first with the original recipient snapshot or the removal commits first.
	start = make(chan struct{})
	removed := make(chan error, 1)
	go func() {
		<-start
		_, err := module.RemoveGroupMember(ctx, created.ID, writer, first.target)
		removed <- err
	}()
	close(start)
	msg, sendErr := module.SendMessage(ctx, chat.SendTextCommand{
		ActorID: first.target, ChatID: created.ID, ClientID: requestID, Text: "Параллельная команда",
	})
	if err := <-removed; err != nil {
		t.Fatal(err)
	}
	if sendErr == nil {
		var recipients int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM message_receipts WHERE message_id=$1", msg.ID).Scan(&recipients); err != nil || recipients != 99 {
			t.Fatalf("snapshot recipients=%d err=%v", recipients, err)
		}
	} else if !errors.Is(sendErr, chat.ErrDialogNotFound) {
		t.Fatalf("send during removal: %v", sendErr)
	}
}
