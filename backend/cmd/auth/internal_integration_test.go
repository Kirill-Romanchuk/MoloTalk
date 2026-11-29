//go:build integration && !windows

package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	internalv1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1"
	internalconnect "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1/molotalkinternalv1connect"
	molotalkv1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
	"github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1/molotalkv1connect"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/bootstrap"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/config"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/internalrpc"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/migrations"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/testcert"
	"github.com/MoloTeam/MoloTalk/backend/internal/testenv"
)

func TestAuthWiresProtectedIntrospection(t *testing.T) {
	dsn := testenv.Shared(t).NewDatabaseDSN(t)
	if err := migrations.Run(t.Context(), dsn); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	ca, err := testcert.NewCA("auth integration")
	if err != nil {
		t.Fatalf("generate test CA: %v", err)
	}
	dir := t.TempDir()
	caFile := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(caFile, ca.PEM, 0600); err != nil {
		t.Fatalf("write test CA: %v", err)
	}
	serverCert, serverKey := writeTestIdentity(t, ca, dir, testcert.LeafOptions{Service: "auth", DNSNames: []string{"localhost"}})
	t.Setenv("DATABASE_URL", dsn)
	t.Setenv("AUTH_JWT_SIGNING_KEY_FILE", testSigningKeyFile(t))
	t.Setenv(internalrpc.EnabledVariable, "true")
	t.Setenv(internalrpc.AddrVariable, "127.0.0.1:9443")
	t.Setenv(internalrpc.ServerCertVariable, serverCert)
	t.Setenv(internalrpc.ServerKeyVariable, serverKey)
	t.Setenv(internalrpc.ClientCAVariable, caFile)

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	listening := make(chan net.Addr, 2)
	done := make(chan struct{})
	var runErr error
	go func() {
		defer close(done)
		runErr = bootstrap.Run(ctx, bootstrap.Options{
			Service: config.Auth, Getenv: os.Getenv, Configure: configure,
			Listen: func(_, _ string) (net.Listener, error) {
				listener, err := net.Listen("tcp4", "127.0.0.1:0")
				if err == nil {
					listening <- listener.Addr()
				}
				return listener, err
			},
		})
	}()
	defer func() {
		cancel()
		<-done
		if runErr != nil {
			t.Errorf("Auth bootstrap: %v", runErr)
		}
	}()
	address := func() *net.TCPAddr {
		t.Helper()
		select {
		case bound := <-listening:
			return bound.(*net.TCPAddr)
		case <-done:
			t.Fatalf("Auth exited before both listeners: %v", runErr)
		case <-ctx.Done():
			t.Fatal("Auth listener did not start")
		}
		return nil
	}
	publicAddr, internalAddr := address(), address()
	publicURL := "http://" + publicAddr.String()
	internalURL := "https://" + internalAddr.String()

	publicHTTP := &http.Client{Timeout: 3 * time.Second}
	defer publicHTTP.CloseIdleConnections()
	public := molotalkv1connect.NewAuthServiceClient(connect.NewClient(connecthttp.NewTransport(publicHTTP, publicURL)))
	const identifier = "alice"
	const testPassword = "Secret1!"
	if _, err := public.Register(ctx, &molotalkv1.RegisterRequest{
		Identifier: identifier, Email: "alice@example.com", DisplayName: "Alice", Password: testPassword,
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	login, err := public.Login(ctx, &molotalkv1.LoginRequest{Identifier: identifier, Password: testPassword})
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	request := &internalv1.IntrospectSessionRequest{
		SessionId: login.GetTokens().GetSessionId(), UserId: login.GetTokens().GetUser().GetId(),
	}
	for _, tc := range []struct {
		service internalrpc.Service
		allowed bool
	}{
		{service: internalrpc.ServiceGateway, allowed: true},
		{service: internalrpc.ServiceMedia},
	} {
		cert, key := writeTestIdentity(t, ca, dir, testcert.LeafOptions{Service: string(tc.service), Client: true})
		settings := internalrpc.Settings{
			Enabled: true, ClientCertFile: cert, ClientKeyFile: key, ServerCAFile: caFile,
			ExpectedService: internalrpc.ServiceAuth, ServerName: "localhost",
		}
		httpClient, err := settings.NewHTTPClient(internalURL)
		if err != nil {
			t.Fatalf("build internal client: %v", err)
		}
		defer httpClient.CloseIdleConnections()
		client := internalconnect.NewAuthInternalServiceClient(connect.NewClient(connecthttp.NewTransport(httpClient, internalURL)))
		result, err := client.IntrospectSession(ctx, request)
		if tc.allowed {
			if err != nil || !result.GetActive() {
				t.Fatalf("Gateway introspection: %v, %v", result, err)
			}
		} else {
			var denied *connect.Error
			if !errors.As(err, &denied) || denied.Code() != connect.CodePermissionDenied {
				t.Fatalf("forbidden service error = %v, want permission_denied", err)
			}
		}
	}

	rootCA := x509.NewCertPool()
	if !rootCA.AppendCertsFromPEM(ca.PEM) {
		t.Fatal("test CA was not accepted")
	}
	anonymous := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: rootCA, ServerName: "localhost", MinVersion: tls.VersionTLS12},
	}}
	defer anonymous.CloseIdleConnections()
	procedure := internalconnect.AuthInternalServiceIntrospectSessionProcedure
	if response, err := anonymous.Post(internalURL+procedure, "application/json", strings.NewReader("{}")); err == nil {
		response.Body.Close()
		t.Fatalf("request without client certificate returned HTTP %d", response.StatusCode)
	}
	response, err := publicHTTP.Post(publicURL+procedure, "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("call to public listener: %v", err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("public listener returned %d for internal RPC", response.StatusCode)
	}
}

func writeTestIdentity(t *testing.T, ca *testcert.CA, dir string, opts testcert.LeafOptions) (string, string) {
	t.Helper()
	leaf, key, err := ca.Issue(opts)
	if err != nil {
		t.Fatalf("issue test identity: %v", err)
	}
	certFile, keyFile, err := testcert.WritePair(dir, opts.Service, leaf, key)
	if err != nil {
		t.Fatalf("write test identity: %v", err)
	}
	return certFile, keyFile
}
