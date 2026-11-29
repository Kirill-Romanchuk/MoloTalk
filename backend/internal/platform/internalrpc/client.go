package internalrpc

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	"github.com/MoloTeam/MoloTalk/backend/internal/platform/httpclient"
)

// NewHTTPClient создаёт HTTPS-клиент с mTLS, проверкой целевого сервиса,
// конечным таймаутом и переносом X-Request-Id через httpclient.Transport.
func (s Settings) NewHTTPClient(target string) (*http.Client, error) {
	if !s.Enabled {
		return nil, ErrDisabled
	}
	parsed, err := url.Parse(strings.TrimSpace(target))
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return nil, errors.New("internalrpc: target must be an https URL with a host")
	}
	if parsed.User != nil {
		return nil, errors.New("internalrpc: target must not contain user information")
	}

	serverName := s.ServerName
	if serverName == "" {
		serverName = parsed.Hostname()
	}
	tlsConfig, err := s.ClientTLSConfig(serverName)
	if err != nil {
		return nil, err
	}

	timeout := s.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}

	base := &http.Transport{
		Proxy:           nil,
		TLSClientConfig: tlsConfig,
	}
	return &http.Client{
		Transport: httpclient.Transport{Base: base},
		Timeout:   timeout,
	}, nil
}

// NewConnectClient собирает Connect-клиент для внутреннего HTTPS-адреса.
func (s Settings) NewConnectClient(target string) (*connect.Client, error) {
	httpClient, err := s.NewHTTPClient(target)
	if err != nil {
		return nil, err
	}
	return connect.NewClient(connecthttp.NewTransport(httpClient, target)), nil
}

// FormatClientError возвращает безопасную категорию отказа без credentials.
func FormatClientError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "internalrpc: call deadline exceeded"
	}
	var connectError *connect.Error
	if errors.As(err, &connectError) {
		return fmt.Sprintf("internalrpc: call failed with code %s", connectError.Code())
	}
	return "internalrpc: call failed"
}

// ClientTimeout возвращает действующий бюджет клиента.
func (s Settings) ClientTimeout() time.Duration {
	if s.Timeout > 0 {
		return s.Timeout
	}
	return DefaultTimeout
}
