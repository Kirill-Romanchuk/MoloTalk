//go:build integration

package recovery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oklog/ulid/v2"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	v1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
	"github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1/molotalkv1connect"
	"github.com/MoloTeam/MoloTalk/backend/internal/chat"
	"github.com/MoloTeam/MoloTalk/backend/internal/chat/chatrpc"
	chatpostgres "github.com/MoloTeam/MoloTalk/backend/internal/chat/postgres"
	"github.com/MoloTeam/MoloTalk/backend/internal/media"
	"github.com/MoloTeam/MoloTalk/backend/internal/media/mediarpc"
	mediapostgres "github.com/MoloTeam/MoloTalk/backend/internal/media/postgres"
	medias3 "github.com/MoloTeam/MoloTalk/backend/internal/media/s3"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/accesstoken"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/clock"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/migrations"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/rpc"
	sqlfiles "github.com/MoloTeam/MoloTalk/backend/migrations"
)

const (
	owner         = "01ARZ3NDEKTSV4RRFFQ69G5FA1"
	member        = "01ARZ3NDEKTSV4RRFFQ69G5FA2"
	outsider      = "01ARZ3NDEKTSV4RRFFQ69G5FA3"
	group         = "01ARZ3NDEKTSV4RRFFQ69G5FA4"
	avatar        = "01ARZ3NDEKTSV4RRFFQ69G5FA5"
	lateMarker    = "01ARZ3NDEKTSV4RRFFQ69G5FA6"
	latestCount   = 100
	totalMessages = 103
)

const snapshotMarker = "01ARZ3NDEKTSV4RRFFQ69G5FA7"

var fixtureTime = time.Date(2026, 1, 31, 12, 0, 0, 0, time.UTC)

func fixtureID(at time.Time, entropy byte) string {
	return ulid.MustNew(ulid.Timestamp(at), bytes.NewReader(bytes.Repeat([]byte{entropy}, 10))).String()
}

func seedHistory(t *testing.T, e *environment) []string {
	t.Helper()
	ctx := t.Context()
	tx, err := e.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal("begin fixture transaction")
	}
	defer tx.Rollback()
	exec := func(statement string, args ...any) {
		if _, err := tx.ExecContext(ctx, statement, args...); err != nil {
			t.Fatalf("seed fixture: %v", err)
		}
	}
	for i, id := range []string{owner, member, outsider} {
		name := fmt.Sprintf("recovery_%d", i)
		exec("INSERT INTO users(id, username, email, display_name, created_at) VALUES ($1,$2,$3,$2,$4)",
			id, name, name+"@example.invalid", fixtureTime.AddDate(0, 0, -40))
	}
	exec(`INSERT INTO channels(id, created_by_id, client_request_id, create_request_hash, kind, name, owner_id, created_at)
		VALUES ($1,$2,$1,'fixture','GROUP','Recovery',$2,$3)`, group, owner, fixtureTime.AddDate(0, 0, -35))
	exec("INSERT INTO channel_members(channel_id,user_id,role,joined_at) VALUES ($1,$2,'ADMIN',$4),($1,$3,'MEMBER',$4)",
		group, owner, member, fixtureTime.AddDate(0, 0, -35))
	ids := make([]string, totalMessages)
	for i := range ids {
		at := fixtureTime.Add(-time.Duration(totalMessages-i) * time.Minute)
		if i < 3 {
			at = fixtureTime.AddDate(0, 0, i-31)
		}
		id, request := fixtureID(at, 1), fixtureID(at, 2)
		ids[i] = id
		exec(`INSERT INTO messages(id,channel_id,author_id,client_message_id,text,revision,created_at,request_hash)
			VALUES ($1,$2,$3,$4,'synthetic message',2,$5,'fixture')`, id, group, owner, request, at)
		exec("INSERT INTO message_receipts(message_id,user_id,delivered_at,read_at) VALUES ($1,$2,$3,$3)", id, member, at)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal("commit history fixture")
	}
	return ids
}

func checkRows(t *testing.T, e *environment, wantVersion int) {
	t.Helper()
	ctx := t.Context()
	version, err := e.schema(ctx)
	if version != wantVersion || err != nil {
		t.Fatalf("schema version %d, want %d", version, wantVersion)
	}
	var messages, receipts, boundary, members, markers int
	err = e.db.QueryRowContext(ctx, `SELECT
	  (SELECT count(*) FROM messages WHERE channel_id=$1 AND revision=2),
	  (SELECT count(*) FROM message_receipts r JOIN messages m ON m.id=r.message_id
	    WHERE m.channel_id=$1 AND r.user_id=$2 AND r.delivered_at=m.created_at AND r.read_at=m.created_at),
	  (SELECT count(*) FROM messages WHERE channel_id=$1 AND created_at IN
	    ($3::timestamptz - interval '29 days',$3::timestamptz - interval '30 days',$3::timestamptz - interval '31 days')),
	  (SELECT count(*) FROM channel_members cm JOIN channels c ON c.id=cm.channel_id
	    WHERE c.id=$1 AND c.owner_id=$4 AND ((cm.user_id=$4 AND cm.role='ADMIN') OR (cm.user_id=$2 AND cm.role='MEMBER'))),
	  (SELECT count(*) FROM users WHERE id=$5)`, group, member, fixtureTime, owner, lateMarker).
		Scan(&messages, &receipts, &boundary, &members, &markers)
	if err != nil || messages != totalMessages || receipts != totalMessages || boundary != 3 || members != 2 || markers != 0 {
		t.Fatalf("history invariants: messages=%d receipts=%d boundaries=%d memberships=%d late markers=%d error=%v",
			messages, receipts, boundary, members, markers, err)
	}
}

func openPool(t *testing.T, target *environment, trace pgx.QueryTracer) *pgxpool.Pool {
	t.Helper()
	config, err := pgxpool.ParseConfig(target.dsn)
	if err != nil {
		t.Fatal("parse recovery PostgreSQL settings")
	}
	config.ConnConfig.Tracer = trace
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal("open restored PostgreSQL pool")
	}
	t.Cleanup(pool.Close)
	return pool
}

type historyTrace chan pgx.TraceQueryStartData

func (trace historyTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "LEFT JOIN LATERAL") {
		select {
		case trace <- data:
		default:
		}
	}
	return ctx
}

func (trace historyTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func checkHistory(t *testing.T, target *environment, ids []string) (time.Duration, pgx.TraceQueryStartData) {
	t.Helper()
	verify := func(_ context.Context, token string) (string, error) {
		if token == member || token == outsider {
			return token, nil
		}
		return "", errors.New("invalid fixture token")
	}
	trace := make(historyTrace, 1)
	module := chat.New(chat.Deps{Texts: chatpostgres.New(openPool(t, target, trace)), CursorKey: append(randBytes(t), randBytes(t)...)})
	server := rpc.NewServer()
	molotalkv1connect.RegisterChatServiceHandler(server, chatrpc.New(module, verify))
	mux := http.NewServeMux()
	rpc.Mount(mux, server)
	api := httptest.NewServer(mux)
	defer api.Close()

	read := func(user string, cursor *string, wantStatus int) *v1.GetMessagesResponse {
		t.Helper()
		body := fmt.Sprintf(`{"chatId":%q,"limit":100}`, group)
		if cursor != nil {
			body = fmt.Sprintf(`{"chatId":%q,"limit":100,"cursor":%q}`, group, *cursor)
		}
		var result v1.GetMessagesResponse
		call(t, api, "ChatService/GetMessages", user, body, wantStatus, &result)
		return &result
	}
	start := time.Now()
	first := read(member, nil, http.StatusOK)
	elapsed := time.Since(start)
	if len(first.Messages) != latestCount || !first.HasMore || first.NextCursor == nil {
		t.Fatal("latest 100 messages or cursor missing")
	}
	second := read(member, first.NextCursor, http.StatusOK)
	if len(second.Messages) != 3 || second.HasMore {
		t.Fatal("oldest history page differs")
	}
	for i, message := range append(second.Messages, first.Messages...) {
		if message.Id != ids[i] || message.GetRevision() != 2 {
			t.Fatalf("history item %d has unexpected ID or revision", i)
		}
	}
	read(outsider, nil, http.StatusNotFound)
	select {
	case query := <-trace:
		return elapsed, query
	default:
		t.Fatal("history SQL was not captured")
		return 0, pgx.TraceQueryStartData{}
	}
}

func call(t *testing.T, server *httptest.Server, method, user, payload string, status int, message proto.Message) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/molotalk.v1."+method, strings.NewReader(payload))
	if err != nil {
		t.Fatal("construct recovery API request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	req.Header.Set("Authorization", "Bearer "+user)
	res, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("call %s", method)
	}
	defer res.Body.Close()
	if res.StatusCode != status {
		t.Fatalf("%s status %d, want %d", method, res.StatusCode, status)
	}
	if status == http.StatusOK {
		raw, err := io.ReadAll(res.Body)
		if err != nil || protojson.Unmarshal(raw, message) != nil {
			t.Fatalf("decode %s response", method)
		}
	}
}

func latestSchema(t *testing.T) int {
	t.Helper()
	files, err := sqlfiles.Files.ReadDir(".")
	if err != nil {
		t.Fatal("read migration inventory")
	}
	latest := 0
	for _, file := range files {
		number, _, found := strings.Cut(file.Name(), "_")
		if !found || !strings.HasSuffix(file.Name(), ".sql") {
			continue
		}
		version, err := strconv.Atoi(number)
		if err != nil {
			t.Fatal("invalid migration version")
		}
		latest = max(latest, version)
	}
	if latest <= 2 {
		t.Fatal("no migration follows the historical schema")
	}
	return latest
}

func TestHistoryRecoveryDrill(t *testing.T) {
	if os.Getenv("MOLOTALK_RECOVERY") != "1" {
		t.Skip("run with MOLOTALK_RECOVERY=1 to start isolated Compose projects")
	}
	latest := latestSchema(t)
	for _, schema := range []int{2, latest} {
		t.Run(fmt.Sprintf("schema_%d", schema), func(t *testing.T) {
			ctx := t.Context()
			source := startEnvironment(t, "source")
			var err error
			if schema == 2 {
				files := fstest.MapFS{}
				for _, name := range []string{"00001_initial_schema.sql", "00002_public_username_private_email.sql"} {
					data, err := sqlfiles.Files.ReadFile(name)
					if err != nil {
						t.Fatal("read historical migration")
					}
					files[name] = &fstest.MapFile{Data: data}
				}
				err = migrations.ApplyFS(ctx, source.db, files)
			} else {
				err = migrations.Apply(ctx, source.db)
			}
			if err != nil {
				t.Fatal(err)
			}
			ids := seedHistory(t, source)
			if schema == latest {
				seedAvatar(t, source)
			}

			marker := time.Now().UTC().Truncate(time.Microsecond)
			if _, err := source.db.ExecContext(ctx, "INSERT INTO users(id,username,email,display_name,created_at) VALUES ($1,'recovery_watermark','watermark@example.invalid','Synthetic watermark',$2)", snapshotMarker, marker); err != nil {
				t.Fatal("commit recovery watermark")
			}
			dir := t.TempDir()
			if err := source.backup(ctx, dir); err != nil {
				t.Fatal(err)
			}
			if _, err := source.db.ExecContext(ctx, `INSERT INTO users(id,username,email,display_name,created_at)
				VALUES ($1,'recovery_late','late@example.invalid','Synthetic marker',now())`, lateMarker); err != nil {
				t.Fatal("commit post-snapshot marker")
			}
			loss := time.Now()
			target := startEnvironment(t, "target")

			if schema == latest {
				rejectCorruptCopy(t, target, dir)
			}
			if err := target.restore(ctx, dir); err != nil {
				t.Fatal(err)
			}
			checkRows(t, target, schema)
			if err := target.restore(ctx, dir); err == nil || !strings.Contains(err.Error(), "target database is not empty") {
				t.Fatalf("restoring onto populated target: %v", err)
			}
			for range 2 {
				if err := migrations.Apply(ctx, target.db); err != nil {
					t.Fatal(err)
				}
				checkRows(t, target, latest)
			}
			elapsed, query := checkHistory(t, target, ids)
			if schema == latest {
				checkAvatar(t, target)
			}
			rto := time.Since(loss)
			checkPlan(t, target, query)
			var recovered time.Time
			if err := target.db.QueryRowContext(ctx, "SELECT created_at FROM users WHERE id=$1", snapshotMarker).Scan(&recovered); err != nil ||
				!recovered.Equal(marker) {
				t.Fatal("restored watermark differs")
			}
			var sourceMarker bool
			if err := source.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE id=$1)", lateMarker).Scan(&sourceMarker); err != nil || !sourceMarker {
				t.Fatal("source post-snapshot marker changed")
			}
			t.Logf("schema=%d fixture_messages=%d observed_RPO=%s observed_RTO=%s latest_100=%s NF_Perf_7_within_1s=%t",
				schema, totalMessages, loss.Sub(recovered), rto, elapsed, elapsed <= time.Second)
		})
	}
}

func rejectCorruptCopy(t *testing.T, target *environment, dir string) {
	t.Helper()
	path := filepath.Join(dir, dumpName)
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("read synthetic dump")
	}
	if err := corruptDump(dir); err != nil {
		t.Fatal("corrupt synthetic copy")
	}
	if err := target.restore(t.Context(), dir); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("corrupted snapshot: %v", err)
	}
	if err := os.WriteFile(path, contents, 0600); err != nil {
		t.Fatal("restore intact fixture archive")
	}
}

func checkPlan(t *testing.T, target *environment, query pgx.TraceQueryStartData) {
	t.Helper()
	ctx := t.Context()
	if _, err := target.db.ExecContext(ctx, "ANALYZE messages"); err != nil {
		t.Fatal("analyze restored history")
	}
	rows, err := target.db.QueryContext(ctx, "EXPLAIN (ANALYZE, BUFFERS, COSTS OFF) "+query.SQL, query.Args...)
	if err != nil {
		t.Fatal("explain restored history query")
	}
	defer rows.Close()
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal("read history query plan")
		}
		t.Log(line)
	}
	if err := rows.Err(); err != nil {
		t.Fatal("finish history query plan")
	}
}

type avatarObject struct {
	key, contentType string
	content          []byte
}

func avatarFixture(t *testing.T) []avatarObject {
	t.Helper()
	original := image.NewRGBA(image.Rect(0, 0, 4, 4))
	thumbnail := image.NewRGBA(image.Rect(0, 0, 2, 2))
	var pngData, jpegData bytes.Buffer
	if err := png.Encode(&pngData, original); err != nil {
		t.Fatal("encode fixture original")
	}
	if err := jpeg.Encode(&jpegData, thumbnail, nil); err != nil {
		t.Fatal("encode fixture thumbnail")
	}
	return []avatarObject{
		{"avatars/versions/recovery/original", "image/png", pngData.Bytes()},
		{"avatars/versions/recovery/thumbnail", "image/jpeg", jpegData.Bytes()},
	}
}

func seedAvatar(t *testing.T, source *environment) {
	t.Helper()
	ctx := t.Context()
	avatarObjects := avatarFixture(t)
	for _, item := range avatarObjects {
		_, err := source.objects.PutObject(ctx, &s3.PutObjectInput{
			Bucket: aws.String(bucket), Key: &item.key, ContentType: &item.contentType, Body: bytes.NewReader(item.content),
		})
		if err != nil {
			t.Fatal("seed private avatar object")
		}
	}
	_, err := source.db.ExecContext(ctx, `INSERT INTO attachments(id,uploader_id,purpose,status,object_key,thumbnail_key,
		filename,content_type,size_bytes,created_at,upload_expires_at,completed_at)
		VALUES ($1,$2,'AVATAR','READY',$3,$4,'recovery.png','image/png',$5,$6,$7,$6)`,
		avatar, owner, avatarObjects[0].key, avatarObjects[1].key, len(avatarObjects[0].content), fixtureTime, fixtureTime.Add(15*time.Minute))
	if err != nil {
		var databaseErr interface{ SQLState() string }
		if errors.As(err, &databaseErr) {
			t.Fatalf("seed published avatar attachment: SQLSTATE %s", databaseErr.SQLState())
		}
		t.Fatal("seed published avatar attachment")
	}
	if _, err := source.db.ExecContext(ctx, "UPDATE users SET avatar_attachment_id=$1 WHERE id=$2", avatar, owner); err != nil {
		t.Fatal("bind fixture avatar")
	}
}

func checkAvatar(t *testing.T, target *environment) {
	t.Helper()
	addr, err := url.Parse(target.endpoint)
	if err != nil {
		t.Fatal("parse target object endpoint")
	}
	proxy := httptest.NewTLSServer(httputil.NewSingleHostReverseProxy(addr))
	defer proxy.Close()
	clk := clock.System{}
	store, err := medias3.New(target.endpoint, proxy.URL, bucket, "recovery-media", target.mediaSecret, clk)
	if err != nil {
		t.Fatal("configure restored Media")
	}
	module := media.New(media.Deps{Attachments: mediapostgres.New(openPool(t, target, nil)), Objects: store, Clock: clk})
	handler := mediarpc.New(module, func(token string) (accesstoken.Claims, error) {
		if token != member {
			return accesstoken.Claims{}, errors.New("invalid fixture token")
		}
		return accesstoken.Claims{UserID: member}, nil
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	server := rpc.NewServer()
	molotalkv1connect.RegisterMediaServiceHandler(server, handler)
	mux := http.NewServeMux()
	rpc.Mount(mux, server)
	api := httptest.NewServer(mux)
	defer api.Close()

	for i, item := range avatarFixture(t) {
		var link v1.GetDownloadURLResponse
		call(t, api, "MediaService/GetDownloadURL", member, fmt.Sprintf(`{"attachmentId":%q,"thumbnail":%t}`, avatar, i == 1),
			http.StatusOK, &link)
		response, err := proxy.Client().Get(link.GetUrl())
		if err != nil {
			t.Fatal("read restored avatar by authorized URL")
		}
		data, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != http.StatusOK || !bytes.Equal(data, item.content) ||
			response.Header.Get("Content-Type") != item.contentType {
			t.Fatalf("restored avatar object %d differs", i)
		}
		response, err = proxy.Client().Get(proxy.URL + "/" + bucket + "/" + item.key)
		if err != nil {
			t.Fatal("check anonymous avatar access")
		}
		response.Body.Close()
		if response.StatusCode != http.StatusForbidden {
			t.Fatalf("anonymous object %d received status %d", i, response.StatusCode)
		}
	}
}
