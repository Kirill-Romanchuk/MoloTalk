// Команда auth запускает процесс Auth.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	internalconnect "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1/molotalkinternalv1connect"
	molotalkv1connect "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1/molotalkv1connect"
	"github.com/MoloTeam/MoloTalk/backend/internal/auth"
	"github.com/MoloTeam/MoloTalk/backend/internal/auth/access"
	"github.com/MoloTeam/MoloTalk/backend/internal/auth/api"
	"github.com/MoloTeam/MoloTalk/backend/internal/auth/password"
	authpostgres "github.com/MoloTeam/MoloTalk/backend/internal/auth/postgres"
	"github.com/MoloTeam/MoloTalk/backend/internal/auth/refresh"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/bootstrap"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/clock"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/config"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/httpserver"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/idgen"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/internalrpc"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/logging"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/rpc"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := bootstrap.Run(ctx, bootstrap.Options{
		Service:   config.Auth,
		Getenv:    os.Getenv,
		Listen:    net.Listen,
		Out:       os.Stdout,
		Configure: configure,
	}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func configure(ctx context.Context) (bootstrap.Application, error) {
	settings, err := auth.LoadSettings(os.Getenv)
	if err != nil {
		return bootstrap.Application{}, err
	}
	internalSettings, err := internalrpc.Load(os.Getenv)
	if err != nil {
		return bootstrap.Application{}, err
	}
	signingKey, err := access.LoadSigningKey(settings.SigningKeyFile)
	if err != nil {
		return bootstrap.Application{}, err
	}

	store, err := authpostgres.Open(ctx, settings.DatabaseURL)
	if err != nil {
		return bootstrap.Application{}, err
	}

	clk := clock.System{}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("service", config.Auth.Name)
	var publisher *api.ProfilePublisher
	var profileEvents auth.ProfilePublisher
	if address := os.Getenv("AUTH_NATS_URL"); address != "" {
		publisher, err = api.OpenProfilePublisher(address, logger)
		if err != nil {
			store.Close()
			return bootstrap.Application{}, err
		}
		profileEvents = publisher
	}
	module := auth.New(auth.Deps{
		Accounts:        store,
		ProfileSettings: store,
		ProfileEvents:   profileEvents,
		Search:          store,
		Sessions:        store,
		SessionReader:   store,
		LoginAttempts:   store,
		Hasher:          password.New(password.DefaultParams),
		Tokens:          access.NewCodec(signingKey, clk),
		RefreshTokens:   refresh.New(),
		Clock:           clk,
		IDs:             idgen.NewSystem(clk),
	})

	app := bootstrap.Application{
		Readiness: []httpserver.ReadinessCheck{store},
		Register: func(routes *httpserver.Routes) error {
			server := rpc.NewServer()
			molotalkv1connect.RegisterAuthServiceHandler(server, api.New(module, logger))
			rpc.Mount(routes, server)
			return nil
		},
		Shutdown: func(context.Context) error {
			if publisher != nil {
				publisher.Close()
			}
			store.Close()
			return nil
		},
	}
	if internalSettings.Enabled {
		server, err := internalrpc.NewServer(internalrpc.Policy{
			internalconnect.AuthInternalServiceIntrospectSessionProcedure: {internalrpc.ServiceGateway: {}},
		}, internalrpc.WithLogger(logging.New(os.Stdout, config.Auth.Name)))
		if err != nil {
			return app, err
		}
		internalconnect.RegisterAuthInternalServiceHandler(server.Connect(), api.NewInternal(module, logger))
		app.Internal = &bootstrap.Internal{Settings: internalSettings, Server: server}
	}
	go pruneLoginAttempts(ctx, store, clk, logger)
	return app, nil
}

func pruneLoginAttempts(ctx context.Context, store *authpostgres.Store, clk clock.Clock, logger *slog.Logger) {
	ticker := time.NewTicker(auth.LoginAttemptWindow)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cleanup, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := store.PruneLoginAttempts(cleanup, clk.Now())
			cancel()
			if err != nil && ctx.Err() == nil {
				logger.WarnContext(ctx, "login window cleanup failed", "reason", "postgres_error")
			}
		}
	}
}
