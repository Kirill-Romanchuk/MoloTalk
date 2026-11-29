//go:build integration

package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"database/sql"
	"encoding/pem"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	_ "github.com/jackc/pgx/v5/stdlib"
	"google.golang.org/protobuf/proto"

	internalv1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1"
	internalconnect "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1/molotalkinternalv1connect"
	"github.com/MoloTeam/MoloTalk/backend/internal/fixtures"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/bootstrap"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/config"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/internalrpc"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/migrations"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/testcert"
	"github.com/MoloTeam/MoloTalk/backend/internal/testenv"
)

func TestMain(m *testing.M) {
	code := m.Run()
	testenv.Terminate()
	os.Exit(code)
}

func TestChatInternalTransport(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	dsn := testenv.Shared(t).NewDatabaseDSN(t)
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

	dir := t.TempDir()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	publicPath := filepath.Join(dir, "verify.pem")
	if err := os.WriteFile(publicPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	cursorPath := filepath.Join(dir, "cursor.key")
	if err := os.WriteFile(cursorPath, make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	ca, err := testcert.NewCA("Chat integration CA")
	if err != nil {
		t.Fatal(err)
	}
	caPath := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(caPath, ca.PEM, 0o600); err != nil {
		t.Fatal(err)
	}

	issue := func(service internalrpc.Service, client bool) (string, string) {
		t.Helper()
		cert, key, err := ca.Issue(testcert.LeafOptions{
			CommonName: string(service), Service: string(service), Client: client,
			DNSNames: []string{string(service)},
		})
		if err != nil {
			t.Fatal(err)
		}
		certPath, keyPath, err := testcert.WritePair(dir, string(service), cert, key)
		if err != nil {
			t.Fatal(err)
		}
		return certPath, keyPath
	}
	serverCert, serverKey := issue(internalrpc.ServiceChat, false)
	t.Setenv("DATABASE_URL", dsn)
	t.Setenv("CHAT_JWT_VERIFY_KEY_FILE", publicPath)
	t.Setenv("CHAT_CURSOR_KEY_FILE", cursorPath)
	t.Setenv(internalrpc.EnabledVariable, "true")
	t.Setenv(internalrpc.AddrVariable, "127.0.0.1:19443")
	t.Setenv(internalrpc.ServerCertVariable, serverCert)
	t.Setenv(internalrpc.ServerKeyVariable, serverKey)
	t.Setenv(internalrpc.ClientCAVariable, caPath)

	addresses := make(chan string, 2)
	done := make(chan error, 1)
	go func() {
		done <- bootstrap.Run(ctx, bootstrap.Options{
			Service: config.Chat, Getenv: os.Getenv, Configure: configure,
			Listen: func(network, _ string) (net.Listener, error) {
				listener, err := net.Listen(network, "127.0.0.1:0")
				if err == nil {
					addresses <- listener.Addr().String()
				}
				return listener, err
			},
		})
	}()
	stopped := false
	defer func() {
		cancel()
		if !stopped {
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
	}()
	nextAddress := func() string {
		t.Helper()
		select {
		case addr := <-addresses:
			return addr
		case err := <-done:
			stopped = true
			t.Fatalf("Chat stopped before listening: %v", err)
		case <-ctx.Done():
			t.Fatalf("Chat did not start: %v", ctx.Err())
		}
		return ""
	}
	nextAddress() // Public listener.
	target := "https://" + nextAddress()
	client := func(service internalrpc.Service) internalconnect.ChatInternalServiceClient {
		t.Helper()
		cert, key := issue(service, true)
		settings := internalrpc.Settings{
			Enabled: true, ClientCertFile: cert, ClientKeyFile: key, ServerCAFile: caPath,
			ServerName: "chat", ExpectedService: internalrpc.ServiceChat,
		}
		transport, err := settings.NewConnectClient(target)
		if err != nil {
			t.Fatal(err)
		}
		return internalconnect.NewChatInternalServiceClient(transport)
	}
	gateway := client(internalrpc.ServiceGateway)
	media := client(internalrpc.ServiceMedia)
	presence := client(internalrpc.ServicePresence)
	const (
		alice  = "01ARZ3NDEKTSV4RRFFQ69G5FA1"
		carol  = "01ARZ3NDEKTSV4RRFFQ69G5FA3"
		dialog = "01ARZ3NDEKTSV4RRFFQ69G5FA4"
	)

	request := &internalv1.CheckChatAccessRequest{UserId: alice, ChatId: dialog}
	access, err := gateway.CheckChatAccess(ctx, request)
	if err != nil || !access.GetAllowed() {
		t.Fatalf("Gateway member access: %v %v", access, err)
	}
	access, err = media.CheckChatAccess(ctx, request)
	if err != nil || !access.GetAllowed() {
		t.Fatalf("Media member access: %v %v", access, err)
	}
	access, err = gateway.CheckChatAccess(ctx, &internalv1.CheckChatAccessRequest{UserId: carol, ChatId: dialog})
	if err != nil || access.GetAllowed() {
		t.Fatalf("nonmember access: %v %v", access, err)
	}
	access, err = media.CheckChatAccess(ctx, &internalv1.CheckChatAccessRequest{
		UserId: alice, ChatId: dialog, AttachmentId: proto.String(dialog),
	})
	if err != nil || access.GetAllowed() {
		t.Fatalf("unverified attachment access: %v %v", access, err)
	}
	if _, err := presence.CheckChatAccess(ctx, request); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("Presence access error: %v", err)
	}

	listRequest := &internalv1.GetUserChatIdsRequest{UserId: alice}
	list, err := gateway.GetUserChatIds(ctx, listRequest)
	if err != nil || !slices.Contains(list.GetChatIds(), dialog) || len(list.GetReadStates()) != len(list.GetChatIds()) {
		t.Fatalf("Gateway dialog state: %v %v", list, err)
	}
	for _, state := range list.GetReadStates() {
		if state.LastReadMessageId != nil || state.GetUnreadCount() != 0 {
			t.Fatalf("expected an empty read state for fixture dialog: %v", state)
		}
	}
	if _, err := media.GetUserChatIds(ctx, listRequest); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("Media listing error: %v", err)
	}

	if _, err := db.ExecContext(ctx, "DELETE FROM channel_members WHERE channel_id=$1 AND user_id=$2", dialog, alice); err != nil {
		t.Fatal(err)
	}
	access, err = gateway.CheckChatAccess(ctx, request)
	if err != nil || access.GetAllowed() {
		t.Fatalf("access after membership removal: %v %v", access, err)
	}
	list, err = gateway.GetUserChatIds(ctx, listRequest)
	if err != nil || slices.Contains(list.GetChatIds(), dialog) {
		t.Fatalf("listing after membership removal: %v %v", list, err)
	}
}
