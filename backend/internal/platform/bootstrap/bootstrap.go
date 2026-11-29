// Package bootstrap собирает процесс из конфигурации, модуля и слушателей.
package bootstrap

import (
	"context"

	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"time"

	"github.com/MoloTeam/MoloTalk/backend/internal/platform/clock"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/config"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/httpserver"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/idgen"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/internalrpc"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/logging"
)

const shutdownTimeout = 5 * time.Second

// Hosted описывает прикладной модуль, который обслуживает процесс.
type Hosted interface {
	Name() string
	Readiness() []httpserver.ReadinessCheck
}

// Application связывает прикладной транспорт и его ресурсы с процессом.
type Application struct {
	Register  func(*httpserver.Routes) error
	Readiness []httpserver.ReadinessCheck
	// Internal can be built using resources opened by Configure.
	Internal *Internal

	// Shutdown освобождает ресурсы, включая захваченные транспортом соединения.
	// Он вызывается после отмены контекста Configure и соблюдает свой бюджет.
	Shutdown func(context.Context) error
}

// Internal описывает отдельный внутренний TLS-слушатель. Он не публикуется
// через Caddy и обслуживает только собственный handler.
type Internal struct {
	Settings internalrpc.Settings
	Server   *internalrpc.Server
}

// Options задаёт зависимости точки входа.
type Options struct {
	Service  config.Service
	Hosted   Hosted
	Getenv   func(string) string
	Listen   func(network, address string) (net.Listener, error)
	Out      io.Writer
	IDs      idgen.IDGenerator
	Internal *Internal

	// Configure открывает ресурсы до регистрации маршрутов и старта HTTP.
	// При частичной ошибке возвращает Application с Shutdown для уже открытых ресурсов.
	Configure func(context.Context) (Application, error)
}

// Run проверяет настройки, открывает слушатели и обслуживает запросы до
// отмены контекста. Ошибка сборки возвращается до начала обслуживания.
func Run(ctx context.Context, options Options) (runErr error) {
	cfg, err := config.Load(options.Service, options.Getenv)
	if err != nil {
		return err
	}
	var internalServer *http.Server
	if options.Internal != nil {
		internalServer, err = options.Internal.Server.NewHTTPServer(options.Internal.Settings)
		if err != nil {
			return &lifecycleError{"configure internal RPC", err}
		}
	}

	runtimeCtx, cancel := context.WithCancel(ctx)
	var app Application
	var started bool
	defer func() {
		cancel()
		if !started {
			runErr = errors.Join(runErr, stopProcess(nil, app.Shutdown))
		}
	}()

	if options.Configure != nil && runtimeCtx.Err() == nil {
		app, err = options.Configure(runtimeCtx)
		if err != nil {
			return &lifecycleError{"configure application", err}
		}
	}
	if runtimeCtx.Err() != nil {
		return nil
	}
	if app.Internal != nil {
		if options.Internal != nil {
			return &lifecycleError{"configure internal RPC", errors.New("internal RPC supplied by Options and Application")}
		}
		internalServer, err = app.Internal.Server.NewHTTPServer(app.Internal.Settings)
		if err != nil {
			return &lifecycleError{"configure internal RPC", err}
		}
	}

	listen := options.Listen
	if listen == nil {
		listen = net.Listen
	}
	ids := options.IDs
	if ids == nil {
		ids = idgen.NewSystem(clock.System{})
	}
	out := options.Out
	if out == nil {
		out = io.Discard
	}

	checks := app.Readiness
	if options.Hosted != nil {
		checks = slices.Concat(options.Hosted.Readiness(), checks)
	}
	handler, err := httpserver.New(httpserver.Options{
		Service: cfg.Service,
		Checks:  checks,
		Timeout: cfg.ReadinessTimeout,
		IDs:     ids,
		Logger:  logging.New(out, cfg.Service),
	}).HandlerWithRoutes(app.Register)
	if err != nil {
		return &lifecycleError{"register application routes", err}
	}
	if runtimeCtx.Err() != nil {
		return nil
	}

	listener, err := listen("tcp", cfg.Addr())
	if err != nil {
		if listener != nil {
			_ = listener.Close()
		}
		return fmt.Errorf("listen on %s: %w", cfg.Addr(), err)
	}
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return runtimeCtx },
	}
	servers := []*http.Server{server}

	var internalListener net.Listener
	if internalServer != nil {
		internalListener, err = listen("tcp", internalServer.Addr)
		if err != nil {
			if internalListener != nil {
				_ = internalListener.Close()
			}
			_ = listener.Close()
			return fmt.Errorf("listen on internal %s: %w", internalServer.Addr, err)
		}
		internalServer.BaseContext = func(net.Listener) context.Context { return runtimeCtx }
		servers = append(servers, internalServer)
	}

	started = true
	serveErrors := make(chan error, len(servers))
	go func() {
		serveErrors <- server.Serve(listener)
	}()
	if internalServer != nil {
		go func() {
			serveErrors <- internalServer.ServeTLS(internalListener, "", "")
		}()
	}

	var serveErr error
	select {
	case serveErr = <-serveErrors:
	case <-runtimeCtx.Done():
	}

	cancel()
	stopErr := stopProcess(servers, app.Shutdown)
	for range len(servers) - 1 {
		err := <-serveErrors
		if !errors.Is(err, http.ErrServerClosed) {
			serveErr = errors.Join(serveErr, err)
		}
	}
	if errors.Is(serveErr, http.ErrServerClosed) {
		serveErr = nil
	}
	return errors.Join(serveErr, stopErr)
}

func stopProcess(servers []*http.Server, shutdown func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	return stopAll(ctx, servers, shutdown)
}

// stop сохраняет прежний контракт остановки одного сервера для проверок.
func stop(ctx context.Context, server *http.Server, shutdown func(context.Context) error) error {
	return stopAll(ctx, []*http.Server{server}, shutdown)
}

func stopAll(ctx context.Context, servers []*http.Server, shutdown func(context.Context) error) error {
	pending := len(servers)
	if shutdown != nil {
		pending++
	}
	results := make(chan error, pending)

	for _, server := range servers {
		if server == nil {
			pending--
			continue
		}
		go func(server *http.Server) {
			results <- server.Shutdown(ctx)
		}(server)
	}
	if shutdown != nil {
		go func() {
			err := shutdown(ctx)
			if err != nil {
				err = &lifecycleError{"shut down application", err}
			}
			results <- err
		}()
	}

	var err error
	for range pending {
		select {
		case result := <-results:
			err = errors.Join(err, result)
		case <-ctx.Done():
			err = errors.Join(err, ctx.Err())
			// Shutdown не закрывает активные HTTP-соединения по истечении бюджета.
			for _, server := range servers {
				if server != nil {
					_ = server.Close()
				}
			}
			return err
		}
	}
	if ctx.Err() != nil {
		for _, server := range servers {
			if server != nil {
				_ = server.Close()
			}
		}
	}
	return err
}

// lifecycleError скрывает детали адаптера при выводе ошибки запуска из cmd.
type lifecycleError struct {
	operation string
	cause     error
}

func (e *lifecycleError) Error() string { return "bootstrap: " + e.operation + " failed" }
func (e *lifecycleError) Unwrap() error { return e.cause }
