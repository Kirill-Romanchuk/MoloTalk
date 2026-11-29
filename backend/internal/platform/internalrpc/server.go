package internalrpc

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"time"

	"connectrpc.com/connect/v2"

	"github.com/MoloTeam/MoloTalk/backend/internal/platform/logging"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/requestid"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/rpc"
)

// Option настраивает внутренний сервер.
type Option func(*serverOptions)

type serverOptions struct {
	logger *logging.Logger
}

// WithLogger подключает безопасный журнал внутренних отказов.
func WithLogger(logger *logging.Logger) Option {
	return func(options *serverOptions) {
		options.logger = logger
	}
}

// Server собирает внутренний Connect с политикой процедур и HTTP middleware,
// которая переносит проверенную сервисную идентичность в контекст.
type Server struct {
	connectServer *connect.Server
	policy        Policy
}

// NewServer создаёт внутренний сервер с явной политикой вызывающих.
// Покрытие зарегистрированных процедур проверяет NewHTTPServer.
func NewServer(policy Policy, options ...Option) (*Server, error) {
	if err := policy.Validate(); err != nil {
		return nil, err
	}
	policy = maps.Clone(policy)
	for procedure, callers := range policy {
		policy[procedure] = maps.Clone(callers)
	}
	settings := serverOptions{}
	for _, option := range options {
		option(&settings)
	}
	return &Server{
		connectServer: rpc.NewServer(authorize(policy, settings.logger)),
		policy:        policy,
	}, nil
}

// Connect возвращает Connect-сервер для регистрации сгенерированных
// внутренних handlers. Регистрировать их нужно до вызова NewHTTPServer.
func (s *Server) Connect() *connect.Server {
	return s.connectServer
}

// NewHTTPServer собирает внутренний listener после регистрации handlers.
// До bind проверяет реестр, политику и настройки взаимного TLS.
func (s *Server) NewHTTPServer(settings Settings) (*http.Server, error) {
	if s == nil || s.connectServer == nil {
		return nil, errors.New("internalrpc: server is required")
	}
	hasProcedures := false
	for spec := range s.connectServer.Specs() {
		hasProcedures = true
		if _, ok := s.policy[spec.Procedure]; !ok {
			return nil, fmt.Errorf("internalrpc: caller policy has no rule for %s", spec.Procedure)
		}
	}
	if !hasProcedures {
		return nil, errors.New("internalrpc: no registered procedures")
	}
	if err := settings.validateServerAddress(); err != nil {
		return nil, err
	}
	tlsConfig, err := settings.ServerTLSConfig()
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	rpc.Mount(mux, s.connectServer)
	return &http.Server{
		Addr:              settings.Addr,
		Handler:           identityMiddleware(mux),
		TLSConfig:         tlsConfig,
		ReadHeaderTimeout: 5 * time.Second,
	}, nil
}

func identityMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.TLS == nil || len(request.TLS.VerifiedChains) == 0 || len(request.TLS.PeerCertificates) == 0 {
			http.Error(writer, "forbidden", http.StatusForbidden)
			return
		}
		service, err := ServiceFromCertificate(request.TLS.PeerCertificates[0])
		if err != nil || !service.Known() {
			http.Error(writer, "forbidden", http.StatusForbidden)
			return
		}

		ctx := WithService(request.Context(), service)
		if id := strings.TrimSpace(request.Header.Get(requestid.Header)); id != "" {
			ctx = requestid.WithContext(ctx, id)
		}
		next.ServeHTTP(writer, request.WithContext(ctx))
	})
}
