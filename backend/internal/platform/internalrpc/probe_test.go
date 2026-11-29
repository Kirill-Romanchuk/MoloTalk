//go:build !integration

package internalrpc_test

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"connectrpc.com/connect/v2"

	internalv1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1"
	internalconnect "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1/molotalkinternalv1connect"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/internalrpc"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/requestid"
)

// TestProbe запускается в Compose как один из двух тестовых участников.
func TestProbe(t *testing.T) {
	switch os.Getenv("PROBE_ROLE") {
	case "server":
		runProbeServer(t)
	case "client":
		runProbeClient(t)
	default:
		t.Skip("PROBE_ROLE is not set")
	}
}

type probeAuthHandler struct {
	delay time.Duration
}

func (h probeAuthHandler) IntrospectSession(ctx context.Context, request *internalv1.IntrospectSessionRequest) (*internalv1.IntrospectSessionResponse, error) {
	id, _ := requestid.FromContext(ctx)
	fmt.Printf("PROBE_SERVER_REQUEST_ID=%s\n", id)
	if h.delay > 0 {
		time.Sleep(h.delay)
	}
	return &internalv1.IntrospectSessionResponse{
		Active: request.GetUserId() == probeUserID && request.GetSessionId() == probeSessionID,
	}, nil
}

func runProbeServer(t *testing.T) {
	settings, err := internalrpc.Load(os.Getenv)
	if err != nil {
		t.Fatalf("load settings: %v", err)
	}
	server, err := internalrpc.NewServer(internalrpc.Policy{
		internalconnect.AuthInternalServiceIntrospectSessionProcedure: {internalrpc.ServiceGateway: {}},
	})
	if err != nil {
		t.Fatalf("internal server: %v", err)
	}
	delay, _ := time.ParseDuration(os.Getenv("PROBE_DELAY"))
	internalconnect.RegisterAuthInternalServiceHandler(server.Connect(), probeAuthHandler{delay: delay})
	httpServer, err := server.NewHTTPServer(settings)
	if err != nil {
		t.Fatalf("configure HTTP server: %v", err)
	}
	listener, err := net.Listen("tcp", httpServer.Addr)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	serveErrors := make(chan error, 1)
	go func() { serveErrors <- httpServer.ServeTLS(listener, "", "") }()
	fmt.Println("PROBE_SERVER_READY")

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	select {
	case err := <-serveErrors:
		t.Fatalf("serve: %v", err)
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdown); err != nil {
			t.Fatalf("shutdown: %v", err)
		}
	}
}

func runProbeClient(t *testing.T) {
	settings, err := internalrpc.Load(os.Getenv)
	if err != nil {
		t.Fatalf("load settings: %v", err)
	}
	target := os.Getenv("PROBE_TARGET")
	if target == "" {
		t.Fatal("PROBE_TARGET is required")
	}
	expect := os.Getenv("PROBE_EXPECT")
	if expect == "reject-old-ca" {
		checkOldCertificateRejected(t, settings, target)
		return
	}

	client, err := settings.NewConnectClient(target)
	if err != nil {
		t.Fatalf("connect client: %v", err)
	}
	auth := internalconnect.NewAuthInternalServiceClient(client)
	if expect == "" || expect == "ok" {
		waitForProbeServer(t, auth)
	} else {
		// Отказы проверяются после запуска сервера.
		time.Sleep(3 * time.Second)
	}

	ctx := context.Background()
	if id := os.Getenv("PROBE_REQUEST_ID"); id != "" {
		ctx = requestid.WithContext(ctx, id)
	}
	response, err := auth.IntrospectSession(ctx, introspectRequest())
	switch expect {
	case "", "ok":
		if err != nil || !response.GetActive() {
			t.Fatalf("typed call = %v, %v; want active session", response, err)
		}
		fmt.Println("PROBE_CLIENT_OK")
	case "denied":
		var connectError *connect.Error
		if !errors.As(err, &connectError) || connectError.Code() != connect.CodePermissionDenied {
			t.Fatalf("call error = %v, want permission_denied", err)
		}
		fmt.Println("PROBE_CLIENT_DENIED")
	case "timeout":
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("call error = %v, want timeout", err)
		}
		fmt.Printf("PROBE_CLIENT_TIMEOUT=%s\n", internalrpc.FormatClientError(err))
	default:
		t.Fatalf("unknown PROBE_EXPECT %q", expect)
	}
}

func checkOldCertificateRejected(t *testing.T, settings internalrpc.Settings, target string) {
	t.Helper()
	endpoint, err := url.Parse(target)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" {
		t.Fatal("probe target must be HTTPS")
	}
	tlsConfig, err := settings.ClientTLSConfig(endpoint.Hostname())
	if err != nil {
		t.Fatalf("client TLS: %v", err)
	}
	var offered atomic.Bool
	// Для проверки отзыва предъявляем старый сертификат даже при списке CA
	// сервера без старого издателя. Штатный клиент оставляет выбор Go TLS.
	tlsConfig.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
		offered.Store(true)
		return &tlsConfig.Certificates[0], nil
	}
	transport := &http.Transport{TLSClientConfig: tlsConfig}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: settings.ClientTimeout()}
	response, err := client.Get(target)
	if response != nil {
		response.Body.Close()
	}
	var remote *net.OpError
	if !offered.Load() || !errors.As(err, &remote) || remote.Op != "remote error" ||
		remote.Err.Error() != "tls: unknown certificate authority" {
		t.Fatalf("old certificate offered = %v, result = %v; want server TLS rejection by CA", offered.Load(), err)
	}
	fmt.Println("PROBE_CLIENT_REJECTED_OLD_CA")
}

func waitForProbeServer(t *testing.T, client internalconnect.AuthInternalServiceClient) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		response, err := client.IntrospectSession(context.Background(), introspectRequest())
		if err == nil && response.GetActive() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("probe server not ready: %v", err)
		}
		time.Sleep(250 * time.Millisecond)
	}
}
