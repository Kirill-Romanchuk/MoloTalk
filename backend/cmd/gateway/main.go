// Команда gateway запускает процесс Gateway.
package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	internalconnect "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1/molotalkinternalv1connect"
	"github.com/MoloTeam/MoloTalk/backend/internal/gateway"
	"github.com/MoloTeam/MoloTalk/backend/internal/gateway/transport"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/accesstoken"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/bootstrap"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/clock"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/config"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/httpserver"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/internalrpc"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := bootstrap.Run(ctx, bootstrap.Options{
		Service: config.Gateway, Getenv: os.Getenv, Listen: net.Listen, Out: os.Stdout, Configure: configure,
	}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func configure(_ context.Context) (bootstrap.Application, error) {
	value := os.Getenv("GATEWAY_LIVE_ENABLED")
	if value == "" {
		return bootstrap.Application{}, nil
	}
	enabled, err := strconv.ParseBool(value)
	if err != nil {
		return bootstrap.Application{}, errors.New("gateway: GATEWAY_LIVE_ENABLED must be boolean")
	}
	if !enabled {
		return bootstrap.Application{}, nil
	}
	for _, key := range []string{"GATEWAY_AUTH_URL", "GATEWAY_CHAT_URL", "GATEWAY_NATS_URL", "GATEWAY_JWT_VERIFY_KEY_FILE"} {
		if strings.TrimSpace(os.Getenv(key)) == "" {
			return bootstrap.Application{}, fmt.Errorf("gateway: %s is required", key)
		}
	}
	origins, err := allowedOrigins(os.Getenv("GATEWAY_ALLOWED_ORIGINS"))
	if err != nil {
		return bootstrap.Application{}, err
	}
	clk := clock.System{}
	verify, err := accesstoken.Load(os.Getenv("GATEWAY_JWT_VERIFY_KEY_FILE"), clk)
	if err != nil {
		return bootstrap.Application{}, fmt.Errorf("gateway: GATEWAY_JWT_VERIFY_KEY_FILE: %w", err)
	}
	settings, err := internalrpc.Load(os.Getenv)
	if err != nil {
		return bootstrap.Application{}, err
	}
	settings.ExpectedService = internalrpc.ServiceAuth
	auth, err := settings.NewConnectClient(os.Getenv("GATEWAY_AUTH_URL"))
	if err != nil {
		return bootstrap.Application{}, fmt.Errorf("gateway: configure Auth mTLS: %w", err)
	}
	settings.ExpectedService = internalrpc.ServiceChat
	chat, err := settings.NewConnectClient(os.Getenv("GATEWAY_CHAT_URL"))
	if err != nil {
		return bootstrap.Application{}, fmt.Errorf("gateway: configure Chat mTLS: %w", err)
	}

	var presenceClient gateway.PresenceClient
	if presenceURL := os.Getenv("GATEWAY_PRESENCE_URL"); presenceURL != "" {
		settings.ExpectedService = internalrpc.ServicePresence
		client, err := settings.NewConnectClient(presenceURL)
		if err != nil {
			return bootstrap.Application{}, fmt.Errorf("gateway: configure Presence mTLS: %w", err)
		}
		presenceClient = transport.Presence{Client: internalconnect.NewPresenceInternalServiceClient(client)}
	}
	module := gateway.New(gateway.Deps{
		Presence: presenceClient,
		Verify: func(raw string) (gateway.Session, error) {
			claims, err := verify(raw)
			return gateway.Session{ID: claims.SessionID, AccountID: claims.UserID, ExpiresAt: claims.ExpiresAt}, err
		},
		Auth:  transport.Auth{Client: internalconnect.NewAuthInternalServiceClient(auth)},
		Chats: transport.Chats{Client: internalconnect.NewChatInternalServiceClient(chat)},
		Clock: clk,
	}, gateway.DefaultLimits())
	broker, err := transport.OpenBroker(os.Getenv("GATEWAY_NATS_URL"), module.Publish)
	if err != nil {
		return bootstrap.Application{}, err
	}
	return bootstrap.Application{
		Readiness: []httpserver.ReadinessCheck{broker},
		Register: func(routes *httpserver.Routes) error {
			routes.Handle("GET /ws", transport.Handler{Module: module, Origins: origins})
			return nil
		},
		Shutdown: func(ctx context.Context) error {
			broker.Close()
			return module.Shutdown(ctx)
		},
	}, nil
}

func allowedOrigins(value string) (map[string]struct{}, error) {
	origins := make(map[string]struct{})
	for _, item := range strings.Split(value, ",") {
		item = strings.TrimSpace(item)
		u, err := url.Parse(item)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
			u.User != nil || u.Path != "" || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(item, "*?#") {
			return nil, errors.New("gateway: GATEWAY_ALLOWED_ORIGINS must contain exact HTTP or HTTPS origins")
		}
		origins[item] = struct{}{}
	}
	return origins, nil
}
