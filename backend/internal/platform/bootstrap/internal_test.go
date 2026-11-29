package bootstrap_test

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	internalv1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1"
	internalconnect "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1/molotalkinternalv1connect"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/bootstrap"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/config"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/internalrpc"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/testcert"
)

func TestInternalListenerServesAndStopsWithPublic(t *testing.T) {
	t.Parallel()

	internal, internalClient := newInternalConfig(t)
	listeners := make(chan net.Listener, 2)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- bootstrap.Run(ctx, bootstrap.Options{
			Service:  config.Auth,
			Getenv:   func(string) string { return "" },
			Out:      os.Stderr,
			Internal: internal,
			Listen: func(string, string) (net.Listener, error) {
				listener, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					return nil, err
				}
				listeners <- listener
				return listener, nil
			},
		})
	}()

	publicListener := waitForListener(t, listeners)
	internalListener := waitForListener(t, listeners)
	waitForHealth(t, "http://"+publicListener.Addr().String())
	_, port, err := net.SplitHostPort(internalListener.Addr().String())
	if err != nil {
		t.Fatalf("split address: %v", err)
	}
	client, err := internalClient.NewConnectClient("https://localhost:" + port)
	if err != nil {
		t.Fatalf("internal client: %v", err)
	}
	response, err := internalconnect.NewAuthInternalServiceClient(client).IntrospectSession(ctx, &internalv1.IntrospectSessionRequest{
		UserId:    "01ARZ3NDEKTSV4RRFFQ69G5FAV",
		SessionId: "01ARZ3NDEKTSV4RRFFQ69G5FAW",
	})
	if err != nil || !response.GetActive() {
		t.Fatalf("internal call = %v, %v; want active session", response, err)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("application did not stop")
	}
	for _, address := range []string{publicListener.Addr().String(), internalListener.Addr().String()} {
		if connection, err := net.DialTimeout("tcp", address, 200*time.Millisecond); err == nil {
			connection.Close()
			t.Errorf("listener %s is still open", address)
		}
	}
}

func TestInternalBindFailureClosesPublicAndResources(t *testing.T) {
	t.Parallel()

	internal, _ := newInternalConfig(t)
	cleaned := make(chan struct{})
	var public net.Listener
	call := 0
	err := bootstrap.Run(context.Background(), bootstrap.Options{
		Service:  config.Auth,
		Getenv:   func(string) string { return "" },
		Internal: internal,
		Configure: func(context.Context) (bootstrap.Application, error) {
			return bootstrap.Application{Shutdown: func(context.Context) error {
				close(cleaned)
				return nil
			}}, nil
		},
		Listen: func(string, string) (net.Listener, error) {
			call++
			if call == 1 {
				listener, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					return nil, err
				}
				public = listener
				return listener, nil
			}
			return nil, errors.New("internal port is busy")
		},
	})
	if err == nil || !strings.Contains(err.Error(), "listen on internal") {
		t.Fatalf("Run = %v, want internal listen failure", err)
	}
	select {
	case <-cleaned:
	default:
		t.Fatal("application shutdown was not called")
	}
	if public == nil {
		t.Fatal("public listener was not opened before the internal failure")
	}
	if connection, err := net.DialTimeout("tcp", public.Addr().String(), 200*time.Millisecond); err == nil {
		connection.Close()
		t.Fatal("public listener was not closed after the internal bind failure")
	}
}

func TestIncompleteInternalConfigurationStopsBeforeListen(t *testing.T) {
	t.Parallel()

	setup, _ := newInternalConfig(t)
	for _, test := range []struct {
		name string
		edit func(*testing.T, *bootstrap.Internal)
		want string
	}{
		{"missing address", func(_ *testing.T, config *bootstrap.Internal) { config.Settings.Addr = "" }, internalrpc.AddrVariable},
		{"missing server", func(_ *testing.T, config *bootstrap.Internal) { config.Server = nil }, "server is required"},
		{"missing key", func(_ *testing.T, config *bootstrap.Internal) { config.Settings.ServerKeyFile = "" }, "server certificate, key and client CA are required"},
		{"missing client CA", func(_ *testing.T, config *bootstrap.Internal) { config.Settings.ClientCAFile = "" }, "server certificate, key and client CA are required"},
		{"empty registry", func(t *testing.T, config *bootstrap.Internal) {
			config.Server = newInternalServer(t, internalrpc.ProposedPolicy())
		}, "no registered procedures"},
		{"missing rule", func(t *testing.T, config *bootstrap.Internal) {
			config.Server = newInternalServer(t, internalrpc.Policy{
				internalconnect.ChatInternalServiceCheckChatAccessProcedure: {internalrpc.ServiceMedia: {}},
			})
			internalconnect.RegisterAuthInternalServiceHandler(config.Server.Connect(), internalAuthFixture{})
		}, "caller policy has no rule for " + internalconnect.AuthInternalServiceIntrospectSessionProcedure},
	} {
		t.Run(test.name, func(t *testing.T) {
			internal := *setup
			test.edit(t, &internal)
			listened := false
			err := bootstrap.Run(context.Background(), bootstrap.Options{
				Service:  config.Auth,
				Getenv:   func(string) string { return "" },
				Internal: &internal,
				Listen: func(string, string) (net.Listener, error) {
					listened = true
					return nil, errors.New("must not listen")
				},
			})
			if cause := errors.Unwrap(err); listened || cause == nil || !strings.Contains(cause.Error(), test.want) {
				t.Fatalf("Run = %v (cause: %v), listened = %v; want %q before bind", err, cause, listened, test.want)
			}
		})
	}
}

type internalAuthFixture struct{}

func (internalAuthFixture) IntrospectSession(context.Context, *internalv1.IntrospectSessionRequest) (*internalv1.IntrospectSessionResponse, error) {
	return &internalv1.IntrospectSessionResponse{Active: true}, nil
}

func TestConfiguredInternalListenerFailureCleansUpBeforeBind(t *testing.T) {
	t.Parallel()

	for _, conflict := range []bool{false, true} {
		name := "invalid TLS"
		want := "client CA are required"
		if conflict {
			name = "two sources"
			want = "supplied by Options and Application"
		}
		t.Run(name, func(t *testing.T) {
			configured, _ := newInternalConfig(t)
			calledShutdown := false
			options := bootstrap.Options{
				Service: config.Auth,
				Getenv:  func(string) string { return "" },
				Configure: func(context.Context) (bootstrap.Application, error) {
					return bootstrap.Application{
						Internal: configured,
						Shutdown: func(context.Context) error {
							calledShutdown = true
							return nil
						},
					}, nil
				},
				Listen: func(string, string) (net.Listener, error) {
					t.Error("listener bound despite invalid internal configuration")
					return nil, errors.New("unexpected bind")
				},
			}
			if conflict {
				options.Internal, _ = newInternalConfig(t)
			} else {
				configured.Settings.ClientCAFile = ""
			}
			err := bootstrap.Run(t.Context(), options)
			if err == nil {
				t.Fatal("bootstrap accepted invalid internal configuration")
			}
			var wrapped interface{ Unwrap() error }
			var cause error
			if errors.As(err, &wrapped) {
				cause = wrapped.Unwrap()
			}
			if cause == nil || !strings.Contains(cause.Error(), want) || !calledShutdown {
				t.Fatalf("error = %v, cause = %v, cleanup = %v, want %q after cleanup", err, cause, calledShutdown, want)
			}
		})
	}
}

func newInternalServer(t *testing.T, policy internalrpc.Policy) *internalrpc.Server {
	t.Helper()
	server, err := internalrpc.NewServer(policy)
	if err != nil {
		t.Fatalf("internal server: %v", err)
	}
	return server
}

func newInternalConfig(t *testing.T) (*bootstrap.Internal, *internalrpc.Settings) {
	t.Helper()

	ca, err := testcert.NewCA("bootstrap-test-ca")
	if err != nil {
		t.Fatalf("CA: %v", err)
	}
	directory := t.TempDir()
	caFile := directory + "/ca.pem"
	if err := os.WriteFile(caFile, ca.PEM, 0o600); err != nil {
		t.Fatalf("write CA: %v", err)
	}
	serverPEM, serverKey, err := ca.Issue(testcert.LeafOptions{
		CommonName: "auth",
		Service:    "auth",
		DNSNames:   []string{"localhost"},
	})
	if err != nil {
		t.Fatalf("server cert: %v", err)
	}
	serverCert, serverKeyFile, err := testcert.WritePair(directory, "server", serverPEM, serverKey)
	if err != nil {
		t.Fatalf("write server pair: %v", err)
	}
	clientPEM, clientKey, err := ca.Issue(testcert.LeafOptions{
		CommonName: "gateway",
		Service:    "gateway",
		Client:     true,
	})
	if err != nil {
		t.Fatalf("client cert: %v", err)
	}
	clientCert, clientKeyFile, err := testcert.WritePair(directory, "client", clientPEM, clientKey)
	if err != nil {
		t.Fatalf("write client pair: %v", err)
	}

	serverSettings := internalrpc.Settings{
		Enabled:        true,
		Addr:           "127.0.0.1:9443",
		ServerCertFile: serverCert,
		ServerKeyFile:  serverKeyFile,
		ClientCAFile:   caFile,
	}
	server := newInternalServer(t, internalrpc.Policy{
		internalconnect.AuthInternalServiceIntrospectSessionProcedure: {internalrpc.ServiceGateway: {}},
	})
	internalconnect.RegisterAuthInternalServiceHandler(server.Connect(), internalAuthFixture{})

	clientSettings := internalrpc.Settings{
		Enabled:         true,
		ClientCertFile:  clientCert,
		ClientKeyFile:   clientKeyFile,
		ServerCAFile:    caFile,
		ExpectedService: internalrpc.ServiceAuth,
		Timeout:         2 * time.Second,
	}
	return &bootstrap.Internal{Settings: serverSettings, Server: server}, &clientSettings
}

func waitForListener(t *testing.T, listeners <-chan net.Listener) net.Listener {
	t.Helper()
	select {
	case listener := <-listeners:
		return listener
	case <-time.After(5 * time.Second):
		t.Fatal("listener was not opened")
		return nil
	}
}
