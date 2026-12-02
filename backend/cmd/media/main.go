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
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return bootstrap.Application{}, errors.New("media: DATABASE_URL is required")
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return bootstrap.Application{}, errors.New("media: invalid database configuration")
	}
	store := postgres.New(pool)
	module := media.New(media.Deps{Attachments: store, Objects: objects, Clock: clk, IDs: idgen.NewSystem(clk)})
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	done := make(chan struct{})
	go func() {
		defer close(done)
		maintain(ctx, module, logger)
	}()
	return bootstrap.Application{
		Readiness: []httpserver.ReadinessCheck{store, objects},
		Register: func(routes *httpserver.Routes) error {
			server := rpc.NewServer()
			molotalkv1connect.RegisterMediaServiceHandler(server, mediarpc.New(module, verify, logger))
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
