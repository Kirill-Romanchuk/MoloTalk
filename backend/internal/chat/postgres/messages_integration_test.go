//go:build integration

package postgres_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/MoloTeam/MoloTalk/backend/internal/chat"
	"github.com/MoloTeam/MoloTalk/backend/internal/chat/postgres"
	"github.com/MoloTeam/MoloTalk/backend/internal/fixtures"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/clock"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/idgen"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/migrations"
	"github.com/MoloTeam/MoloTalk/backend/internal/testenv"
)

const (
	writer    = "01ARZ3NDEKTSV4RRFFQ69G5FA1"
	reader    = "01ARZ3NDEKTSV4RRFFQ69G5FA2"
	outsider  = "01ARZ3NDEKTSV4RRFFQ69G5FA3"
	direct    = "01ARZ3NDEKTSV4RRFFQ69G5FA4"
	group     = "01ARZ3NDEKTSV4RRFFQ69G5FA5"
	requestID = "01ARZ3NDEKTSV4RRFFQ69G5FA7"
)

type publication func(context.Context, chat.Message) error

func (publish publication) PublishMessage(ctx context.Context, event chat.MessageEvent) error {
	return publish(ctx, event.Message)
}

func messageDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := testenv.Shared(t).NewDatabaseDSN(t)
	if err := migrations.Run(t.Context(), dsn); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := fixtures.Load(t.Context(), db, fixtures.Basic); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func textModule(pool *pgxpool.Pool, publish chat.MessageEvents) *chat.Module {
	clk := clock.NewManual(time.Unix(1795968000, 0))
	return chat.New(chat.Deps{Texts: postgres.New(pool), Events: publish, CursorKey: bytes.Repeat([]byte{3}, 32),
		Clock: clk, IDs: idgen.NewSystem(clk)})
}

func TestTextTransactionIdempotencyAndPublish(t *testing.T) {
	ctx := t.Context()
	pool := messageDatabase(t)
	var sent atomic.Int32
	var visible atomic.Bool
	service := textModule(pool, publication(func(ctx context.Context, message chat.Message) error {
		var count int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM messages WHERE id=$1", message.ID).Scan(&count); err != nil {
			return err
		}
		visible.Store(count == 1)
		sent.Add(1)
		return errors.New("broker offline")
	}))
	command := chat.SendTextCommand{ActorID: writer, ChatID: direct, ClientID: requestID, Text: strings.Repeat("😺", 4096)}
	type result struct {
		message chat.Message
		err     error
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	for range 2 {
		go func() {
			<-start
			message, err := service.SendMessage(ctx, command)
			results <- result{message, err}
		}()
	}
	close(start)
	left, right := <-results, <-results
	if left.err != nil || right.err != nil || left.message.ID == "" || left.message.ID != right.message.ID {
		t.Fatalf("parallel sends returned IDs %q/%q and errors %v/%v", left.message.ID, right.message.ID, left.err, right.err)
	}
	if sent.Load() != 1 || !visible.Load() {
		t.Fatalf("publish calls=%d, committed message visible=%v", sent.Load(), visible.Load())
	}
	var recipients []string
	if err := pool.QueryRow(ctx, "SELECT array_agg(user_id::text ORDER BY user_id) FROM message_receipts WHERE message_id=$1",
		left.message.ID).Scan(&recipients); err != nil || !slices.Equal(recipients, []string{reader}) {
		t.Fatalf("recipients=%v, error=%v", recipients, err)
	}
	page, err := service.GetMessages(ctx, reader, chat.HistoryRequest{ChatID: direct})
	if err != nil || len(page.Messages) != 1 || page.Messages[0].Body != command.Text {
		t.Fatalf("committed message absent from history: %v (items %d)", err, len(page.Messages))
	}

	for _, example := range []struct {
		name   string
		change func(*chat.SendTextCommand)
		want   error
	}{
		{"changed content", func(c *chat.SendTextCommand) { c.Text = "different" }, chat.ErrMessageConflict},
		{"4097 code points", func(c *chat.SendTextCommand) { c.Text += "😺" }, chat.ErrInvalidMessageInput},
		{"whitespace", func(c *chat.SendTextCommand) { c.Text = " \t\u2003" }, chat.ErrInvalidMessageInput},
		{"attachment", func(c *chat.SendTextCommand) { c.AttachmentIDs = []string{requestID} }, chat.ErrAttachmentsPending},
		{"foreign chat", func(c *chat.SendTextCommand) { c.ActorID = outsider }, chat.ErrDialogNotFound},
	} {
		t.Run(example.name, func(t *testing.T) {
			changed := command
			example.change(&changed)
			if _, err := service.SendMessage(ctx, changed); !errors.Is(err, example.want) {
				t.Fatalf("error=%v, want=%v", err, example.want)
			}
		})
	}
	if sent.Load() != 1 {
		t.Fatalf("rejected requests published events: %d", sent.Load())
	}
}

func TestTextSnapshotsMembershipAndRollsBackAfterReceiptFailure(t *testing.T) {
	ctx := t.Context()
	pool := messageDatabase(t)
	var published atomic.Int32
	service := textModule(pool, publication(func(context.Context, chat.Message) error {
		published.Add(1)
		return nil
	}))
	if _, err := pool.Exec(ctx, `CREATE FUNCTION reject_receipt() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'test failure'; END $$;
		CREATE TRIGGER reject_receipt BEFORE INSERT ON message_receipts
		FOR EACH ROW EXECUTE FUNCTION reject_receipt();`); err != nil {
		t.Fatal(err)
	}
	command := chat.SendTextCommand{ActorID: writer, ChatID: group, ClientID: requestID, Text: "test"}
	if _, err := service.SendMessage(ctx, command); !errors.Is(err, chat.ErrDialogUnavailable) {
		t.Fatalf("expected simulated insert failure, got %v", err)
	}
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM messages WHERE client_message_id=$1", requestID).Scan(&count); err != nil || count != 0 || published.Load() != 0 {
		t.Fatalf("rollback leaked message or event: count=%d, events=%d, err=%v", count, published.Load(), err)
	}
	if _, err := pool.Exec(ctx, "DROP TRIGGER reject_receipt ON message_receipts"); err != nil {
		t.Fatal(err)
	}

	change, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer change.Rollback(ctx)
	if _, err := change.Exec(ctx, "SELECT id FROM channels WHERE id=$1 FOR UPDATE", group); err != nil {
		t.Fatal(err)
	}
	started, result := make(chan struct{}), make(chan error, 1)
	go func() {
		close(started)
		_, err := service.SendMessage(ctx, command)
		result <- err
	}()
	<-started
	if _, err := change.Exec(ctx, "DELETE FROM channel_members WHERE channel_id=$1 AND user_id=$2", group, outsider); err != nil {
		t.Fatal(err)
	}
	if err := change.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	var recipients []string
	if err := pool.QueryRow(ctx, `
		SELECT array_agg(r.user_id::text ORDER BY r.user_id)
		FROM message_receipts r JOIN messages m ON m.id=r.message_id WHERE m.client_message_id=$1`,
		requestID).Scan(&recipients); err != nil || !slices.Equal(recipients, []string{reader}) || published.Load() != 1 {
		t.Fatalf("recipients=%v, events=%d, err=%v", recipients, published.Load(), err)
	}
}

func TestReadHistoryModesAndCursorPrivacy(t *testing.T) {
	ctx := t.Context()
	pool := messageDatabase(t)
	service := textModule(pool, nil)
	id := func(index int) string { return fmt.Sprintf("01ARZ3NDEKTSV4RRFFQ69G5%03d", index) }
	for i := 1; i <= 6; i++ {
		if _, err := pool.Exec(ctx, `
			INSERT INTO messages(id, channel_id, author_id, client_message_id, text, revision, created_at, request_hash, deleted_at)
			VALUES ($1,$2,$3,$1,'private tombstone body',1,now(),'fixture',CASE WHEN $4 THEN now() END)`,
			id(i), direct, writer, i == 3); err != nil {
			t.Fatal(err)
		}
	}
	two := 2
	before, after, bounded := chat.HistoryBefore, chat.HistoryAfter, chat.HistoryRange
	low, high := id(2), id(5)
	for _, example := range []struct {
		name     string
		request  chat.HistoryRequest
		expected []int
	}{
		{"latest", chat.HistoryRequest{ChatID: direct, Limit: &two}, []int{5, 6, 3, 4, 1, 2}},
		{"before", chat.HistoryRequest{ChatID: direct, Limit: &two, Mode: &before, To: &high}, []int{3, 4, 1, 2}},
		{"after", chat.HistoryRequest{ChatID: direct, Limit: &two, Mode: &after, From: &low}, []int{3, 4, 5, 6}},
		{"range", chat.HistoryRequest{ChatID: direct, Limit: &two, Mode: &bounded, From: &low, To: &high}, []int{2, 3, 4, 5}},
	} {
		t.Run(example.name, func(t *testing.T) {
			request := example.request
			var ids []string
			for {
				page, err := service.GetMessages(ctx, reader, request)
				if err != nil {
					t.Fatal(err)
				}
				for _, item := range page.Messages {
					ids = append(ids, item.ID)
					if item.ID == id(3) && (item.DeletedAt == nil || item.Body != "") {
						t.Fatalf("tombstone exposes data: %+v", item)
					}
				}
				if page.Cursor == "" {
					break
				}
				request = chat.HistoryRequest{ChatID: direct, Limit: &two, Cursor: &page.Cursor}
			}
			want := make([]string, 0, len(example.expected))
			for _, index := range example.expected {
				want = append(want, id(index))
			}
			if !slices.Equal(ids, want) {
				t.Fatalf("order=%v, want=%v", ids, want)
			}
		})
	}

	first, err := service.GetMessages(ctx, reader, chat.HistoryRequest{ChatID: direct, Limit: &two})
	if err != nil || first.Cursor == "" {
		t.Fatalf("first page=%v error=%v", first, err)
	}
	requireInvalid := func(actor string, query chat.HistoryRequest) {
		t.Helper()
		if _, err := service.GetMessages(ctx, actor, query); !errors.Is(err, chat.ErrInvalidMessageInput) {
			t.Fatalf("cursor query accepted: %v", err)
		}
	}
	query := chat.HistoryRequest{ChatID: direct, Limit: &two, Cursor: &first.Cursor}
	requireInvalid(writer, query)
	requireInvalid(reader, chat.HistoryRequest{ChatID: group, Limit: &two, Cursor: &first.Cursor})
	requireInvalid(reader, chat.HistoryRequest{ChatID: direct, Cursor: &first.Cursor})
	requireInvalid(reader, chat.HistoryRequest{ChatID: direct, Limit: &two, Cursor: &first.Cursor, Mode: &before})
	forged := "X" + first.Cursor[1:]
	requireInvalid(reader, chat.HistoryRequest{ChatID: direct, Limit: &two, Cursor: &forged})
	if _, err := pool.Exec(ctx, "DELETE FROM channel_members WHERE channel_id=$1 AND user_id=$2", direct, reader); err != nil {
		t.Fatal(err)
	}
	if _, err := service.GetMessages(ctx, reader, query); !errors.Is(err, chat.ErrDialogNotFound) {
		t.Fatalf("removed participant read history: %v", err)
	}
}
