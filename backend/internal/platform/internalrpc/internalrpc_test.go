package internalrpc_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect/v2"

	internalv1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1"
	internalconnect "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1/molotalkinternalv1connect"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/internalrpc"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/logging"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/requestid"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/testcert"
)

type certificateSet struct {
	dir      string
	certFile string
	keyFile  string
	caPEM    []byte
}

func newCA(t *testing.T) *testcert.CA {
	t.Helper()
	ca, err := testcert.NewCA("internal-rpc-test-ca")
	if err != nil {
		t.Fatalf("create CA: %v", err)
	}
	return ca
}

func issue(t *testing.T, ca *testcert.CA, service string, client bool, dns []string, notBefore, notAfter time.Time, omitURI bool) certificateSet {
	t.Helper()

	directory := t.TempDir()
	certificatePEM, keyPEM, err := ca.Issue(testcert.LeafOptions{
		CommonName:     service,
		Service:        service,
		DNSNames:       dns,
		Client:         client,
		NotBefore:      notBefore,
		NotAfter:       notAfter,
		OmitServiceURI: omitURI,
	})
	if err != nil {
		t.Fatalf("issue leaf: %v", err)
	}
	certFile, keyFile, err := testcert.WritePair(directory, "leaf", certificatePEM, keyPEM)
	if err != nil {
		t.Fatalf("write leaf: %v", err)
	}
	return certificateSet{dir: directory, certFile: certFile, keyFile: keyFile, caPEM: ca.PEM}
}

func serverSettings(t *testing.T, server certificateSet, clientCA []byte) internalrpc.Settings {
	t.Helper()
	caFile := server.dir + "/client-ca.pem"
	if err := os.WriteFile(caFile, clientCA, 0o600); err != nil {
		t.Fatalf("write client CA: %v", err)
	}
	return internalrpc.Settings{
		Enabled:        true,
		Addr:           "127.0.0.1:9443",
		ServerCertFile: server.certFile,
		ServerKeyFile:  server.keyFile,
		ClientCAFile:   caFile,
	}
}

func clientSettings(t *testing.T, client, server certificateSet, expected internalrpc.Service, timeout time.Duration) internalrpc.Settings {
	t.Helper()
	caFile := client.dir + "/server-ca.pem"
	if err := os.WriteFile(caFile, server.caPEM, 0o600); err != nil {
		t.Fatalf("write server CA: %v", err)
	}
	return internalrpc.Settings{
		Enabled:         true,
		ClientCertFile:  client.certFile,
		ClientKeyFile:   client.keyFile,
		ServerCAFile:    caFile,
		ExpectedService: expected,
		Timeout:         timeout,
	}
}

type harness struct {
	address string
	url     string
	calls   atomic.Int64
	service atomic.Value
	request atomic.Value
	entered chan struct{}
	delay   atomic.Int64
}

func startServer(t *testing.T, settings internalrpc.Settings, policy internalrpc.Policy, options ...internalrpc.Option) *harness {
	t.Helper()

	server, err := internalrpc.NewServer(policy, options...)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	h := &harness{entered: make(chan struct{}, 1)}
	internalconnect.RegisterAuthInternalServiceHandler(server.Connect(), h)
	httpServer, err := server.NewHTTPServer(settings)
	if err != nil {
		t.Fatalf("new HTTP server: %v", err)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = httpServer.ServeTLS(listener, "", "") }()
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	h.address = listener.Addr().String()
	h.url = "https://localhost:" + port
	t.Cleanup(func() {
		_ = httpServer.Close()
		_ = listener.Close()
	})
	return h
}

func (h *harness) IntrospectSession(ctx context.Context, _ *internalv1.IntrospectSessionRequest) (*internalv1.IntrospectSessionResponse, error) {
	h.calls.Add(1)
	if service, ok := internalrpc.ServiceFromContext(ctx); ok {
		h.service.Store(service)
	}
	if id, ok := requestid.FromContext(ctx); ok {
		h.request.Store(id)
	}
	select {
	case h.entered <- struct{}{}:
	default:
	}
	if delay := time.Duration(h.delay.Load()); delay > 0 {
		time.Sleep(delay)
	}
	return &internalv1.IntrospectSessionResponse{Active: true}, nil
}

const probeUserID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
const probeSessionID = "01ARZ3NDEKTSV4RRFFQ69G5FAW"

func introspectRequest() *internalv1.IntrospectSessionRequest {
	return &internalv1.IntrospectSessionRequest{UserId: probeUserID, SessionId: probeSessionID}
}

func call(t *testing.T, settings internalrpc.Settings, baseURL, requestID string) error {
	t.Helper()

	client, err := settings.NewConnectClient(baseURL)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	ctx := context.Background()
	if requestID != "" {
		ctx = requestid.WithContext(ctx, requestID)
	}
	response, err := internalconnect.NewAuthInternalServiceClient(client).IntrospectSession(ctx, introspectRequest())
	if err == nil && !response.GetActive() {
		t.Fatal("typed response did not report an active session")
	}
	return err
}

func TestDisabledByDefault(t *testing.T) {
	t.Parallel()

	settings, err := internalrpc.Load(func(string) string { return "" })
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if settings.Enabled {
		t.Fatal("internal mode is enabled without configuration")
	}
	if _, err := settings.ServerTLSConfig(); !errors.Is(err, internalrpc.ErrDisabled) {
		t.Fatalf("ServerTLSConfig error = %v, want disabled", err)
	}
}

func TestIncompleteConfigurationFails(t *testing.T) {
	t.Parallel()

	base := map[string]string{
		"INTERNAL_RPC_ENABLED":          "true",
		"INTERNAL_RPC_ADDR":             "127.0.0.1:9443",
		"INTERNAL_RPC_SERVER_CERT_FILE": "server.pem",
		"INTERNAL_RPC_SERVER_KEY_FILE":  "server.key",
		"INTERNAL_RPC_CLIENT_CA_FILE":   "ca.pem",
	}
	for name, mutate := range map[string]func(map[string]string){
		"missing address": func(values map[string]string) { delete(values, "INTERNAL_RPC_ADDR") },
		"bad address":     func(values map[string]string) { values["INTERNAL_RPC_ADDR"] = "missing-port" },
		"missing CA":      func(values map[string]string) { delete(values, "INTERNAL_RPC_CLIENT_CA_FILE") },
		"missing cert":    func(values map[string]string) { delete(values, "INTERNAL_RPC_SERVER_CERT_FILE") },
		"bad enabled":     func(values map[string]string) { values["INTERNAL_RPC_ENABLED"] = "sometimes" },
	} {
		t.Run(name, func(t *testing.T) {
			values := make(map[string]string, len(base))
			for key, value := range base {
				values[key] = value
			}
			mutate(values)
			settings, err := internalrpc.Load(func(key string) string { return values[key] })
			if err == nil && name != "bad enabled" {
				err = settings.ValidateServer()
			}
			if err == nil {
				t.Fatal("configuration validation succeeded with incomplete settings")
			}
			if strings.Contains(err.Error(), "server.pem") || strings.Contains(err.Error(), "server.key") {
				t.Errorf("error leaks a configured path: %v", err)
			}
		})
	}
}

func TestPolicyValidation(t *testing.T) {
	t.Parallel()

	if err := internalrpc.ProposedPolicy().Validate(); err != nil {
		t.Fatalf("proposed policy: %v", err)
	}
	if err := (internalrpc.Policy(nil)).Validate(); err == nil {
		t.Fatal("nil policy accepted")
	}
	missing := internalrpc.ProposedPolicy()
	delete(missing, internalconnect.AuthInternalServiceIntrospectSessionProcedure)
	if err := missing.Validate(); err != nil {
		t.Fatalf("policy for a subset of procedures: %v", err)
	}
	unknown := internalrpc.ProposedPolicy()
	unknown["/unknown.Service/Method"] = map[internalrpc.Service]struct{}{internalrpc.ServiceGateway: {}}
	if err := unknown.Validate(); err == nil {
		t.Fatal("policy with an unknown procedure accepted")
	}
	if _, err := internalrpc.NewServer(nil); err == nil {
		t.Fatal("server accepted a nil policy")
	}
	if (internalrpc.Policy{}).Allows(internalconnect.AuthInternalServiceIntrospectSessionProcedure, internalrpc.ServiceGateway) {
		t.Fatal("missing rule allowed the caller")
	}
}

func TestServerTLSRejectsMismatchedPairAndEmptyCA(t *testing.T) {
	t.Parallel()

	ca := newCA(t)
	server := issue(t, ca, "auth", false, []string{"localhost"}, time.Time{}, time.Time{}, false)
	client := issue(t, ca, "gateway", true, nil, time.Time{}, time.Time{}, false)
	mismatched := internalrpc.Settings{
		Enabled:        true,
		ServerCertFile: server.certFile,
		ServerKeyFile:  client.keyFile,
		ClientCAFile:   server.dir + "/ca.pem",
	}
	if err := os.WriteFile(server.dir+"/ca.pem", ca.PEM, 0o600); err != nil {
		t.Fatalf("write CA: %v", err)
	}
	if _, err := mismatched.ServerTLSConfig(); err == nil {
		t.Fatal("mismatched certificate and key accepted")
	}

	empty := internalrpc.Settings{
		Enabled:        true,
		ServerCertFile: server.certFile,
		ServerKeyFile:  server.keyFile,
		ClientCAFile:   server.dir + "/empty.pem",
	}
	if err := os.WriteFile(server.dir+"/empty.pem", nil, 0o600); err != nil {
		t.Fatalf("write empty CA: %v", err)
	}
	if _, err := empty.ServerTLSConfig(); err == nil {
		t.Fatal("empty CA accepted")
	}
}

func TestMutualTLSAndServiceIdentity(t *testing.T) {
	t.Parallel()

	ca := newCA(t)
	server := issue(t, ca, "auth", false, []string{"localhost"}, time.Time{}, time.Time{}, false)
	client := issue(t, ca, "gateway", true, nil, time.Time{}, time.Time{}, false)

	harness := startServer(t, serverSettings(t, server, ca.PEM), internalrpc.ProposedPolicy())
	settings := clientSettings(t, client, server, internalrpc.ServiceAuth, 2*time.Second)

	if err := call(t, settings, harness.url, "request-1"); err != nil {
		t.Fatalf("allowed call: %v", err)
	}
	if harness.calls.Load() != 1 {
		t.Errorf("handler calls = %d, want 1", harness.calls.Load())
	}
	if service, _ := harness.service.Load().(internalrpc.Service); service != internalrpc.ServiceGateway {
		t.Errorf("handler service = %q, want gateway", service)
	}
	if id, _ := harness.request.Load().(string); id != "request-1" {
		t.Errorf("handler request id = %q", id)
	}
}

func TestServerRejectsUntrustedOrInvalidClient(t *testing.T) {
	t.Parallel()

	ca := newCA(t)
	otherCA := newCA(t)
	serverCert := issue(t, ca, "auth", false, []string{"localhost"}, time.Time{}, time.Time{}, false)
	serverSettings := serverSettings(t, serverCert, ca.PEM)

	cases := []struct {
		name   string
		client certificateSet
	}{
		{name: "unknown CA", client: issue(t, otherCA, "gateway", true, nil, time.Time{}, time.Time{}, false)},
		{name: "expired", client: issue(t, ca, "gateway", true, nil, time.Now().Add(-2*time.Hour), time.Now().Add(-time.Hour), false)},
		{name: "missing URI SAN", client: issue(t, ca, "gateway", true, nil, time.Time{}, time.Time{}, true)},
		{name: "unknown URI SAN", client: issue(t, ca, "rogue", true, nil, time.Time{}, time.Time{}, false)},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			harness := startServer(t, serverSettings, internalrpc.ProposedPolicy())
			settings := clientSettings(t, testCase.client, serverCert, internalrpc.ServiceAuth, time.Second)
			if err := call(t, settings, harness.url, "rejected"); err == nil {
				t.Fatal("call succeeded with an invalid client certificate")
			}
			if harness.calls.Load() != 0 {
				t.Fatal("handler was called for an invalid client")
			}
		})
	}
}

func TestClientRejectsWrongServerNameAndIdentity(t *testing.T) {
	t.Parallel()

	ca := newCA(t)
	client := issue(t, ca, "gateway", true, nil, time.Time{}, time.Time{}, false)

	t.Run("wrong DNS", func(t *testing.T) {
		server := issue(t, ca, "auth", false, []string{"wrong.example"}, time.Time{}, time.Time{}, false)
		harness := startServer(t, serverSettings(t, server, ca.PEM), internalrpc.ProposedPolicy())
		settings := clientSettings(t, client, server, internalrpc.ServiceAuth, time.Second)
		if err := call(t, settings, harness.url, "wrong-dns"); err == nil {
			t.Fatal("call succeeded with a mismatched server DNS name")
		}
	})

	t.Run("wrong service identity", func(t *testing.T) {
		server := issue(t, ca, "chat", false, []string{"localhost"}, time.Time{}, time.Time{}, false)
		harness := startServer(t, serverSettings(t, server, ca.PEM), internalrpc.ProposedPolicy())
		settings := clientSettings(t, client, server, internalrpc.ServiceAuth, time.Second)
		if err := call(t, settings, harness.url, "wrong-service"); err == nil {
			t.Fatal("call succeeded with an unexpected server service identity")
		}
	})

	t.Run("missing service URI", func(t *testing.T) {
		server := issue(t, ca, "auth", false, []string{"localhost"}, time.Time{}, time.Time{}, true)
		harness := startServer(t, serverSettings(t, server, ca.PEM), internalrpc.ProposedPolicy())
		settings := clientSettings(t, client, server, internalrpc.ServiceAuth, time.Second)
		if err := call(t, settings, harness.url, "missing-uri"); err == nil {
			t.Fatal("call succeeded without a server service URI")
		}
	})
}

func TestPolicyDeniesTrustedServiceWithoutPermission(t *testing.T) {
	t.Parallel()

	ca := newCA(t)
	server := issue(t, ca, "auth", false, []string{"localhost"}, time.Time{}, time.Time{}, false)
	media := issue(t, ca, "media", true, nil, time.Time{}, time.Time{}, false)
	logs := &bytes.Buffer{}
	harness := startServer(t, serverSettings(t, server, ca.PEM), internalrpc.ProposedPolicy(),
		internalrpc.WithLogger(logging.New(logs, "internal")))

	settings := clientSettings(t, media, server, internalrpc.ServiceAuth, time.Second)
	err := call(t, settings, harness.url, "denied-request")
	var connectError *connect.Error
	if !errors.As(err, &connectError) || connectError.Code() != connect.CodePermissionDenied {
		t.Fatalf("error = %v, want permission_denied", err)
	}
	if harness.calls.Load() != 0 {
		t.Fatal("handler was called for a service without permission")
	}
	output := logs.String()
	if !strings.Contains(output, "denied-request") || !strings.Contains(output, "internal_rpc:procedure_not_allowed") {
		t.Errorf("policy denial log = %q", output)
	}
	if strings.Contains(output, "PRIVATE KEY") || strings.Contains(output, "BEGIN CERTIFICATE") {
		t.Errorf("policy denial log contains credentials: %q", output)
	}
}

func TestSpoofedHeadersAndBodyDoNotGrantAccess(t *testing.T) {
	t.Parallel()

	ca := newCA(t)
	server := issue(t, ca, "auth", false, []string{"localhost"}, time.Time{}, time.Time{}, false)
	gateway := issue(t, ca, "gateway", true, nil, time.Time{}, time.Time{}, false)
	harness := startServer(t, serverSettings(t, server, ca.PEM), internalrpc.ProposedPolicy())

	clientSettings := clientSettings(t, gateway, server, internalrpc.ServiceAuth, time.Second)
	httpClient, err := clientSettings.NewHTTPClient(harness.url)
	if err != nil {
		t.Fatalf("HTTP client: %v", err)
	}
	request, err := http.NewRequest(http.MethodPost, harness.url+internalconnect.AuthInternalServiceIntrospectSessionProcedure, strings.NewReader(`{"userId":"`+probeUserID+`","sessionId":"`+probeSessionID+`"}`))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Connect-Protocol-Version", "1")
	request.Header.Set("Authorization", "Bearer user-token")
	request.Header.Set("X-Service", "media")
	response, err := httpClient.Do(request)
	if err != nil {
		t.Fatalf("spoofed call: %v", err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("spoofed call status = %d", response.StatusCode)
	}
	if service, _ := harness.service.Load().(internalrpc.Service); service != internalrpc.ServiceGateway {
		t.Errorf("handler saw service %q, want gateway from TLS", service)
	}
}

func TestTimeoutAndRequestIDCorrelation(t *testing.T) {
	t.Parallel()

	ca := newCA(t)
	server := issue(t, ca, "auth", false, []string{"localhost"}, time.Time{}, time.Time{}, false)
	gateway := issue(t, ca, "gateway", true, nil, time.Time{}, time.Time{}, false)
	harness := startServer(t, serverSettings(t, server, ca.PEM), internalrpc.ProposedPolicy())
	delay := 2 * time.Second
	harness.delay.Store(int64(delay))

	settings := clientSettings(t, gateway, server, internalrpc.ServiceAuth, 500*time.Millisecond)
	client, err := settings.NewConnectClient(harness.url)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	ctx := requestid.WithContext(context.Background(), "request-timeout")
	started := time.Now()
	result := make(chan error, 1)
	go func() {
		_, err := internalconnect.NewAuthInternalServiceClient(client).IntrospectSession(ctx, introspectRequest())
		result <- err
	}()

	select {
	case <-harness.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not start before the client timeout")
	}
	var callErr error
	select {
	case callErr = <-result:
	case <-time.After(3 * time.Second):
		t.Fatal("call did not return after the timeout")
	}
	elapsed := time.Since(started)
	if callErr == nil {
		t.Fatal("call succeeded despite the client timeout")
	}
	if elapsed >= delay {
		t.Errorf("call waited %v, want less than %v", elapsed, delay)
	}
	if id, _ := harness.request.Load().(string); id != "request-timeout" {
		t.Errorf("handler request id = %q, want request-timeout", id)
	}
	if strings.Contains(internalrpc.FormatClientError(callErr), "gateway") ||
		strings.Contains(internalrpc.FormatClientError(callErr), "PRIVATE KEY") {
		t.Fatal("client diagnostics contain credentials")
	}
}

func TestNoClientCertificateFailsHandshake(t *testing.T) {
	t.Parallel()

	ca := newCA(t)
	server := issue(t, ca, "auth", false, []string{"localhost"}, time.Time{}, time.Time{}, false)
	harness := startServer(t, serverSettings(t, server, ca.PEM), internalrpc.ProposedPolicy())

	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca.PEM) {
		t.Fatal("append CA")
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		RootCAs:    pool,
		ServerName: "localhost",
		MinVersion: tls.VersionTLS12,
	}}}
	response, err := client.Get(harness.url + internalconnect.AuthInternalServiceIntrospectSessionProcedure)
	if err == nil {
		response.Body.Close()
		t.Fatal("TLS connection succeeded without a client certificate")
	}
	if harness.calls.Load() != 0 {
		t.Fatal("handler was called without a client certificate")
	}
}

func TestUnknownProcedureIsNotDispatched(t *testing.T) {
	t.Parallel()

	ca := newCA(t)
	server := issue(t, ca, "auth", false, []string{"localhost"}, time.Time{}, time.Time{}, false)
	gateway := issue(t, ca, "gateway", true, nil, time.Time{}, time.Time{}, false)
	harness := startServer(t, serverSettings(t, server, ca.PEM), internalrpc.ProposedPolicy())

	settings := clientSettings(t, gateway, server, internalrpc.ServiceAuth, time.Second)
	httpClient, err := settings.NewHTTPClient(harness.url)
	if err != nil {
		t.Fatalf("HTTP client: %v", err)
	}
	request, _ := http.NewRequest(http.MethodPost, harness.url+"/molotalk.internal.v1.AuthInternalService/Unknown", strings.NewReader(`{}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Connect-Protocol-Version", "1")
	response, err := httpClient.Do(request)
	if err != nil {
		t.Fatalf("unknown procedure: %v", err)
	}
	response.Body.Close()
	if response.StatusCode == http.StatusOK {
		t.Fatal("unknown procedure returned success")
	}
	if harness.calls.Load() != 0 {
		t.Fatal("handler was called for an unknown procedure")
	}
}

func TestClientConfigurationValidation(t *testing.T) {
	t.Parallel()

	ca := newCA(t)
	server := issue(t, ca, "auth", false, []string{"localhost"}, time.Time{}, time.Time{}, false)
	client := issue(t, ca, "gateway", true, nil, time.Time{}, time.Time{}, false)
	settings := clientSettings(t, client, server, internalrpc.ServiceAuth, time.Second)

	if _, err := settings.NewHTTPClient("http://localhost:9443"); err == nil {
		t.Fatal("plain HTTP target accepted")
	}
	if _, err := settings.NewHTTPClient("https://user:pass@localhost:9443"); err == nil {
		t.Fatal("target with user information accepted")
	}
	withoutIdentity := settings
	withoutIdentity.ExpectedService = ""
	if _, err := withoutIdentity.NewHTTPClient("https://localhost:9443"); err == nil {
		t.Fatal("client without expected service accepted")
	}
}

func TestServiceFromCertificateRequiresSingleKnownURI(t *testing.T) {
	t.Parallel()

	ca := newCA(t)
	cases := []struct {
		name string
		opts testcert.LeafOptions
	}{
		{name: "missing", opts: testcert.LeafOptions{Service: "gateway", Client: true, OmitServiceURI: true}},
		{name: "unknown", opts: testcert.LeafOptions{Service: "rogue", Client: true}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			certificatePEM, _, err := ca.Issue(testCase.opts)
			if err != nil {
				t.Fatalf("issue: %v", err)
			}
			block, _ := pem.Decode(certificatePEM)
			if block == nil {
				t.Fatal("decode PEM")
			}
			certificate, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if _, err := internalrpc.ServiceFromCertificate(certificate); err == nil {
				t.Fatal("invalid service certificate accepted")
			}
		})
	}
}
