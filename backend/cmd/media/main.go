// Команда media запускает процесс Media.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	internalconnect "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1/molotalkinternalv1connect"
	"github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1/molotalkv1connect"
	"github.com/MoloTeam/MoloTalk/backend/internal/media"
	"github.com/MoloTeam/MoloTalk/backend/internal/media/mediarpc"
	"github.com/MoloTeam/MoloTalk/backend/internal/media/postgres"
	"github.com/MoloTeam/MoloTalk/backend/internal/media/s3"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/accesstoken"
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
		Service: config.Media, Getenv: os.Getenv, Listen: net.Listen, Out: os.Stdout, Configure: configure,
	}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func configure(ctx context.Context) (bootstrap.Application, error) {
	clk := clock.System{}
	verify, err := accesstoken.Load(os.Getenv("MEDIA_JWT_VERIFY_KEY_FILE"), clk)
	if err != nil {
		return bootstrap.Application{}, err
	}
	objects, err := s3.New(os.Getenv("MEDIA_S3_ENDPOINT"), os.Getenv("MEDIA_S3_ORIGIN"), os.Getenv("MEDIA_S3_BUCKET"),
		os.Getenv("MEDIA_S3_ACCESS_KEY"), os.Getenv("MEDIA_S3_SECRET_KEY"), clk)
	if err != nil {
		return bootstrap.Application{}, err
	}
	settings, err := internalrpc.Load(os.Getenv)
	if err != nil {
		return bootstrap.Application{}, err
	}
	var chat media.ChatAccess
	if address := os.Getenv("MEDIA_CHAT_URL"); address != "" {
		clientSettings := settings
		clientSettings.ExpectedService = internalrpc.ServiceChat
		client, err := clientSettings.NewConnectClient(address)
		if err != nil {
			return bootstrap.Application{}, fmt.Errorf("media: configure Chat mTLS: %w", err)
		}
		chat = mediarpc.ChatAccess{Client: internalconnect.NewChatInternalServiceClient(client)}
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return bootstrap.Application{}, errors.New("media: DATABASE_URL is required")
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return bootstrap.Application{}, errors.New("media: invalid database configuration")
	}
	store := postgres.New(pool)
	deps := media.Deps{Attachments: store, Objects: objects, Clock: clk, IDs: idgen.NewSystem(clk), Chat: chat, Reservations: store}
	if chat != nil {
		deps.MessageFiles = store
	}
	module := media.New(deps)
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	handler := mediarpc.New(module, verify, logger)
	var internal *bootstrap.Internal
	if settings.Enabled {
		policy := internalrpc.ProposedPolicy()
		server, err := internalrpc.NewServer(internalrpc.Policy{
			internalconnect.MediaInternalServiceReserveAttachmentsProcedure:           policy[internalconnect.MediaInternalServiceReserveAttachmentsProcedure],
			internalconnect.MediaInternalServiceResolveAttachmentReservationProcedure: policy[internalconnect.MediaInternalServiceResolveAttachmentReservationProcedure],
		}, internalrpc.WithLogger(logging.New(os.Stdout, config.Media.Name)))
		if err != nil {
			pool.Close()
			return bootstrap.Application{}, err
		}
		internalconnect.RegisterMediaInternalServiceHandler(server.Connect(), handler)
		internal = &bootstrap.Internal{Settings: settings, Server: server}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		maintain(ctx, module, logger)
	}()
	return bootstrap.Application{
		Readiness: []httpserver.ReadinessCheck{store, objects},
		Internal:  internal,
		Register: func(routes *httpserver.Routes) error {
			server := rpc.NewServer()
			molotalkv1connect.RegisterMediaServiceHandler(server, handler)
			rpc.Mount(routes, server)
			return nil
		},
		Shutdown: func(ctx context.Context) error {
			select {
			case <-done:
				pool.Close()
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}, nil
}

func maintain(ctx context.Context, module *media.Module, logger *slog.Logger) {
	cleanup := time.NewTicker(30 * time.Second)
	reconcile := time.NewTicker(10 * time.Minute)
	defer cleanup.Stop()
	defer reconcile.Stop()
	run := func(operation string, limit time.Duration, fn func(context.Context) error) {
		work, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		if err := fn(work); err != nil && ctx.Err() == nil {
			logger.WarnContext(ctx, "media maintenance failed", "operation", operation)
		}
	}
	run("cleanup", 20*time.Second, module.Cleanup)
	run("reconcile", time.Minute, module.ReconcileCandidates)
	for {
		select {
		case <-ctx.Done():
			return
		case <-cleanup.C:
			run("cleanup", 20*time.Second, module.Cleanup)
		case <-reconcile.C:
			run("reconcile", time.Minute, module.ReconcileCandidates)
		}
	}
}
