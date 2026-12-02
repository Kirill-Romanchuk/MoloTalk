//go:build integration

package migrations_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/MoloTeam/MoloTalk/backend/internal/platform/migrations"
	"github.com/MoloTeam/MoloTalk/backend/internal/testenv"
	sqlmigrations "github.com/MoloTeam/MoloTalk/backend/migrations"
)

func TestMain(m *testing.M) {
	code := m.Run()
	testenv.Terminate()
	os.Exit(code)
}

// prepare возвращает отдельную БД с применёнными миграциями.
func prepare(t *testing.T) *sql.DB {
	t.Helper()

	db := testenv.Shared(t).NewDatabase(t)
	if err := migrations.Apply(context.Background(), db); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	return db
}

func TestReapplyKeepsData(t *testing.T) {
	db := prepare(t)
	ctx := context.Background()

	mustExec(t, db, `INSERT INTO users (id, username, email, display_name, created_at)
		VALUES ('01ARZ3NDEKTSV4RRFFQ69G5FA1', 'alice', 'alice@example.com', 'Alice', '2026-10-19T09:00:00Z')`)

	if err := migrations.Apply(ctx, db); err != nil {
		t.Fatalf("second apply: %v", err)
	}

	var versions int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM goose_db_version WHERE version_id = 2`).Scan(&versions); err != nil {
		t.Fatalf("count versions: %v", err)
	}
	if versions != 1 {
		t.Fatalf("version 2 recorded %d times, want 1", versions)
	}

	var displayName string
	if err := db.QueryRowContext(ctx, `SELECT display_name FROM users WHERE id = '01ARZ3NDEKTSV4RRFFQ69G5FA1'`).Scan(&displayName); err != nil {
		t.Fatalf("control row: %v", err)
	}
	if displayName != "Alice" {
		t.Fatalf("display_name = %q, want Alice", displayName)
	}
}

func TestConcurrentApplySerializes(t *testing.T) {
	db := testenv.Shared(t).NewDatabase(t)
	ctx := context.Background()

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for index := range errs {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			errs[index] = migrations.Apply(ctx, db)
		}(index)
	}
	wg.Wait()

	for index, err := range errs {
		if err != nil {
			t.Fatalf("migrator %d: %v", index, err)
		}
	}

	var versions int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM goose_db_version WHERE version_id = 1`).Scan(&versions); err != nil {
		t.Fatalf("count versions: %v", err)
	}
	if versions != 1 {
		t.Fatalf("version 1 recorded %d times, want 1", versions)
	}
}

func TestBrokenMigrationRollsBack(t *testing.T) {
	db := prepare(t)
	ctx := context.Background()
	var latest int
	if err := db.QueryRowContext(ctx, `SELECT max(version_id) FROM goose_db_version`).Scan(&latest); err != nil {
		t.Fatal(err)
	}
	brokenVersion := latest + 1

	broken := fstest.MapFS{
		fmt.Sprintf("%05d_broken.sql", brokenVersion): &fstest.MapFile{Data: []byte(`-- +goose Up
CREATE TABLE broken_table (id integer);
INSERT INTO missing_table VALUES (1);

-- +goose Down
DROP TABLE broken_table;
`)},
	}

	err := migrations.ApplyFS(ctx, db, broken)
	if err == nil {
		t.Fatal("broken migration was applied without an error")
	}

	var exists sql.NullString
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('public.broken_table')::text`).Scan(&exists); err != nil {
		t.Fatalf("check broken table: %v", err)
	}
	if exists.Valid {
		t.Fatalf("broken migration left table %q", exists.String)
	}

	var recorded int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM goose_db_version WHERE version_id = $1`, brokenVersion).Scan(&recorded); err != nil {
		t.Fatalf("count broken version: %v", err)
	}
	if recorded != 0 {
		t.Fatalf("broken version recorded %d times, want 0", recorded)
	}

	var versions int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM goose_db_version WHERE version_id = 1`).Scan(&versions); err != nil {
		t.Fatalf("count version 1: %v", err)
	}
	if versions != 1 {
		t.Fatalf("version 1 lost after failure: %d", versions)
	}
}

func TestAccountFieldsUpgradeFromEmptyInitialSchema(t *testing.T) {
	db := testenv.Shared(t).NewDatabase(t)
	ctx := t.Context()
	const initialFile = "00001_initial_schema.sql"
	initial, err := sqlmigrations.Files.ReadFile(initialFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrations.ApplyFS(ctx, db, fstest.MapFS{initialFile: {Data: initial}}); err != nil {
		t.Fatalf("apply initial schema: %v", err)
	}
	if err := migrations.Apply(ctx, db); err != nil {
		t.Fatalf("upgrade initial schema: %v", err)
	}
	mustExec(t, db, `INSERT INTO users (id, username, email, display_name, created_at)
		VALUES ('01ARZ3NDEKTSV4RRFFQ69G5FA1', 'alice', 'alice@example.com', 'Alice', now())`)
	var username, email string
	if err := db.QueryRowContext(ctx, `SELECT username, email FROM users`).Scan(&username, &email); err != nil ||
		username != "alice" || email != "alice@example.com" {
		t.Fatalf("read upgraded user: username=%q, email=%q, error=%v", username, email, err)
	}
}

func TestMessageAttachmentsUpgradePreservesExistingTextAndAvatar(t *testing.T) {
	db := testenv.Shared(t).NewDatabase(t)
	ctx := t.Context()
	before := fstest.MapFS{}
	for _, name := range []string{
		"00001_initial_schema.sql", "00002_public_username_private_email.sql", "00003_avatar_lifecycle.sql",
	} {
		data, err := sqlmigrations.Files.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		before[name] = &fstest.MapFile{Data: data}
	}
	if err := migrations.ApplyFS(ctx, db, before); err != nil {
		t.Fatal(err)
	}
	const user = "01ARZ3NDEKTSV4RRFFQ69G5FA1"
	const avatar = "01ARZ3NDEKTSV4RRFFQ69G5FA2"
	const chat = "01ARZ3NDEKTSV4RRFFQ69G5FA3"
	const message = "01ARZ3NDEKTSV4RRFFQ69G5FA4"
	mustExec(t, db, `INSERT INTO users (id, username, email, display_name, created_at)
		VALUES ($1,'alice','alice@example.test','Alice',now())`, user)
	mustExec(t, db, `INSERT INTO channels (id, created_by_id, kind, direct_pair_key, created_at)
		VALUES ($1,$2,'DIRECT','direct-upgrade-test',now())`, chat, user)
	mustExec(t, db, `INSERT INTO messages (id,channel_id,author_id,client_message_id,text,revision,created_at,request_hash)
		VALUES ($1,$2,$3,$1,'previous text',1,now(),'previous hash')`, message, chat, user)
	mustExec(t, db, `INSERT INTO attachments
		(id,uploader_id,purpose,status,object_key,filename,content_type,size_bytes,created_at,upload_expires_at)
		VALUES ($1,$2,'AVATAR','READY','avatars/versions/old/original','old.png','image/png',42,now(),now())`, avatar, user)
	mustExec(t, db, `UPDATE users SET avatar_attachment_id = $1 WHERE id = $2`, avatar, user)
	for range 2 {
		if err := migrations.Apply(ctx, db); err != nil {
			t.Fatal(err)
		}
	}
	var body, key string
	if err := db.QueryRowContext(ctx, `SELECT m.text, a.object_key FROM messages m
		JOIN users u ON u.id = m.author_id JOIN attachments a ON a.id = u.avatar_attachment_id
		WHERE m.id = $1`, message).Scan(&body, &key); err != nil || body != "previous text" || key != "avatars/versions/old/original" {
		t.Fatalf("existing data changed: text=%q key=%q err=%v", body, key, err)
	}
	var versions, commands int
	if err := db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM goose_db_version WHERE version_id = 4),
		(SELECT count(*) FROM chat_attachment_commands)`).Scan(&versions, &commands); err != nil || versions != 1 || commands != 0 {
		t.Fatalf("version=%d commands=%d err=%v", versions, commands, err)
	}
}

func TestMigrateDiagnosticsHidesSecret(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "migrate.exe")
	build := exec.Command("go", "build", "-o", binary, "../../../cmd/migrate")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build migrate: %v\n%s", err, output)
	}

	const secret = "supersecret-marker-9f3c"

	cases := []struct {
		name string
		dsn  string
	}{
		{name: "invalid dsn", dsn: secret},
		{name: "unreachable", dsn: "postgres://molotalk:" + secret + "@127.0.0.1:1/molotalk?sslmode=disable&connect_timeout=1"},
	}

	for _, tc := range cases {
		command := exec.Command(binary)
		command.Env = append(os.Environ(), "DATABASE_URL="+tc.dsn, "MIGRATE_TIMEOUT=3s")

		started := time.Now()
		output, err := command.CombinedOutput()
		elapsed := time.Since(started)

		if err == nil {
			t.Fatalf("%s: command succeeded, want failure", tc.name)
		}
		if elapsed > 30*time.Second {
			t.Fatalf("%s: command took %v", tc.name, elapsed)
		}
		if strings.Contains(string(output), secret) {
			t.Fatalf("%s: output leaks the secret:\n%s", tc.name, output)
		}
		if strings.Contains(string(output), "postgres://") {
			t.Fatalf("%s: output leaks the DSN:\n%s", tc.name, output)
		}
	}
}

func mustExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()

	if _, err := db.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatalf("exec: %v\n%s", err, query)
	}
}

func expectState(t *testing.T, err error, want string) {
	t.Helper()

	if err == nil {
		t.Fatalf("expected SQLSTATE %s, got no error", want)
	}
	var pgError *pgconn.PgError
	if !errors.As(err, &pgError) {
		t.Fatalf("expected SQLSTATE %s, got %v", want, err)
	}
	if pgError.Code != want {
		t.Fatalf("SQLSTATE = %s, want %s (%v)", pgError.Code, want, err)
	}
}
