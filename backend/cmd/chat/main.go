// Команда chat запускает процесс Chat.
package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/jackc/pgx/v5/pgxpool"

	internalconnect "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1/molotalkinternalv1connect"
	"github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1/molotalkv1connect"
	"github.com/MoloTeam/MoloTalk/backend/internal/chat"
	"github.com/MoloTeam/MoloTalk/backend/internal/chat/chatrpc"
	"github.com/MoloTeam/MoloTalk/backend/internal/chat/postgres"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/bootstrap"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/chooser"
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
		Service:   config.Chat,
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
	clk := clock.System{}
	verify, err := chatrpc.LoadTokenVerifier(os.Getenv("CHAT_JWT_VERIFY_KEY_FILE"), clk)
	if err != nil {
		return bootstrap.Application{}, err
	}
	cursorKey, err := os.ReadFile(os.Getenv("CHAT_CURSOR_KEY_FILE"))
	if err != nil || len(cursorKey) < sha256.Size {
		return bootstrap.Application{}, errors.New("chat: CHAT_CURSOR_KEY_FILE must contain at least 32 random bytes")
	}
	settings, err := internalrpc.Load(os.Getenv)
	if err != nil {
		return bootstrap.Application{}, err
	}

	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return bootstrap.Application{}, errors.New("chat: DATABASE_URL is required")
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return bootstrap.Application{}, errors.New("chat: invalid database configuration")
	}
	store := postgres.New(pool)
	var publisher *chatrpc.Publisher
	var events chat.MessageEvents
	var receiptEvents chat.ReceiptEvents
	var groupEvents chat.GroupEvents
	if address := os.Getenv("CHAT_NATS_URL"); address != "" {
		publisher, err = chatrpc.OpenPublisher(address, logging.New(os.Stdout, config.Chat.Name))
		if err != nil {
			pool.Close()
			return bootstrap.Application{}, err
		}
		events = publisher
		receiptEvents = publisher
		groupEvents = publisher
	}
	module := chat.New(chat.Deps{
		Dialogs: store, Texts: store, Events: events, Access: store, CursorKey: cursorKey,
		Clock: clk, IDs: idgen.NewSystem(clk), Receipts: store, ReceiptEvents: receiptEvents,
		Groups: store, UnitOfWork: store, Chooser: chooser.Random{}, GroupEvents: groupEvents,
	})
	app := bootstrap.Application{
		Readiness: []httpserver.ReadinessCheck{store},
		Register: func(routes *httpserver.Routes) error {
			server := rpc.NewServer()
			molotalkv1connect.RegisterChatServiceHandler(server, chatrpc.New(module, verify))
			rpc.Mount(routes, server)
			return nil
		},
		Shutdown: func(context.Context) error {
			if publisher != nil {
				publisher.Close()
			}
			pool.Close()
			return nil
		},
	}
	if settings.Enabled {
		policy := internalrpc.ProposedPolicy()
		server, err := internalrpc.NewServer(internalrpc.Policy{
			internalconnect.ChatInternalServiceGetUserChatIdsProcedure:  policy[internalconnect.ChatInternalServiceGetUserChatIdsProcedure],
			internalconnect.ChatInternalServiceCheckChatAccessProcedure: policy[internalconnect.ChatInternalServiceCheckChatAccessProcedure],
		}, internalrpc.WithLogger(logging.New(os.Stdout, config.Chat.Name)))
		if err != nil {
			return app, err
		}
		internalconnect.RegisterChatInternalServiceHandler(server.Connect(), chatrpc.NewInternal(module))
		app.Internal = &bootstrap.Internal{Settings: settings, Server: server}
	}
	return app, nil
}
