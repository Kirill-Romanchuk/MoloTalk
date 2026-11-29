//go:build integration

package postgres_test

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/MoloTeam/MoloTalk/backend/internal/chat"
	"github.com/MoloTeam/MoloTalk/backend/internal/chat/postgres"
	"github.com/MoloTeam/MoloTalk/backend/internal/fixtures"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/clock"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/idgen"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/migrations"
	"github.com/MoloTeam/MoloTalk/backend/internal/testenv"
)

func TestMain(m *testing.M) {
	code := m.Run()
	testenv.Terminate()
	os.Exit(code)
}

func TestDialogsAgainstMigratedDatabase(t *testing.T) {
	dsn := testenv.Shared(t).NewDatabaseDSN(t)
	ctx := t.Context()
	if err := migrations.Run(ctx, dsn); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := fixtures.Load(ctx, db, fixtures.Basic); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	const (
		alice = "01ARZ3NDEKTSV4RRFFQ69G5FA1"
		bob   = "01ARZ3NDEKTSV4RRFFQ69G5FA2"
		carol = "01ARZ3NDEKTSV4RRFFQ69G5FA3"
		oldID = "01ARZ3NDEKTSV4RRFFQ69G5FA4"
		badID = "01ARZ3NDEKTSV4RRFFQ69G5FA7"
	)
	now := clock.NewManual(time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC))
	module := chat.New(chat.Deps{
		Dialogs: postgres.New(pool), IDs: idgen.NewSystem(now), Clock: now,
		CursorKey: bytes.Repeat([]byte{7}, 32),
	})
	if found, err := module.CreateDirectChat(ctx, bob, alice); err != nil || found.ID != oldID || len(found.Members) != 2 {
		t.Fatalf("legacy dialog=%+v err=%v", found, err)
	}
	if _, err := module.CreateDirectChat(ctx, alice, badID); !errors.Is(err, chat.ErrDialogNotFound) {
		t.Fatalf("unknown user error: %v", err)
	}

	type result struct {
		dialog chat.Dialog
		err    error
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	go func() {
		<-start
		d, err := module.CreateDirectChat(ctx, alice, carol)
		results <- result{d, err}
	}()
	go func() {
		<-start
		d, err := module.CreateDirectChat(ctx, carol, alice)
		results <- result{d, err}
	}()
	close(start)
	a, b := <-results, <-results
	if a.err != nil || b.err != nil || a.dialog.ID == "" || a.dialog.ID != b.dialog.ID ||
		len(a.dialog.Members) != 2 || len(b.dialog.Members) != 2 {
		t.Fatalf("concurrent results: %+v %+v", a, b)
	}

	if _, err := module.GetChat(ctx, bob, a.dialog.ID); !errors.Is(err, chat.ErrDialogNotFound) {
		t.Fatalf("third party error: %v", err)
	}
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM channels WHERE kind='DIRECT'").Scan(&count); err != nil || count != 2 {
		t.Fatalf("direct chats=%d err=%v", count, err)
	}

	one := 1
	page, err := module.ListChats(ctx, alice, &one, "")
	if err != nil || len(page.Dialogs) != 1 || page.Dialogs[0].ID != a.dialog.ID || page.NextCursor == "" {
		t.Fatalf("first page=%+v err=%v", page, err)
	}
	next, err := module.ListChats(ctx, alice, &one, page.NextCursor)
	if err != nil || len(next.Dialogs) != 1 || next.Dialogs[0].Kind != "GROUP" || next.NextCursor == "" {
		t.Fatalf("next page=%+v err=%v", next, err)
	}
}
