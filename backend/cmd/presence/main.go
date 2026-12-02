package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/nats-io/nats.go"
	redis "github.com/redis/go-redis/v9"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"

	internalv1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1"
	internalconnect "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/internalrpc/v1/molotalkinternalv1connect"
	v1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
	"github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1/molotalkv1connect"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/accesstoken"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/bootstrap"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/clock"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/config"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/events"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/httpserver"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/idgen"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/internalrpc"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/logging"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/rpc"
	"github.com/MoloTeam/MoloTalk/backend/internal/presence"
	"github.com/MoloTeam/MoloTalk/backend/internal/presence/redisstore"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := bootstrap.Run(ctx, bootstrap.Options{
		Service: config.Presence, Getenv: os.Getenv, Listen: net.Listen, Out: os.Stdout, Configure: configure,
	}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func configure(ctx context.Context) (bootstrap.Application, error) {
	redisURL := os.Getenv("PRESENCE_REDIS_URL")
	if redisURL == "" {
		return bootstrap.Application{}, nil
	}
	options, err := redis.ParseURL(redisURL)
	if err != nil {
		return bootstrap.Application{}, errors.New("presence: invalid Redis URL")
	}
	options.MaxRetries = -1
	options.ContextTimeoutEnabled = true
	options.ReadTimeout = 2 * time.Second
	options.WriteTimeout = 2 * time.Second
	clk := clock.System{}
	verify, err := accesstoken.Load(os.Getenv("PRESENCE_JWT_VERIFY_KEY_FILE"), clk)
	if err != nil {
		return bootstrap.Application{}, err
	}
	settings, err := internalrpc.Load(os.Getenv)
	if err != nil {
		return bootstrap.Application{}, err
	}
	settings.ExpectedService = internalrpc.ServiceChat
	chat, err := settings.NewConnectClient(os.Getenv("PRESENCE_CHAT_URL"))
	if err != nil {
		return bootstrap.Application{}, err
	}
	log := logging.New(os.Stdout, config.Presence.Name)
	all := internalrpc.ProposedPolicy()
	internal, err := internalrpc.NewServer(internalrpc.Policy{
		internalconnect.PresenceInternalServiceHeartbeatProcedure:  all[internalconnect.PresenceInternalServiceHeartbeatProcedure],
		internalconnect.PresenceInternalServiceDisconnectProcedure: all[internalconnect.PresenceInternalServiceDisconnectProcedure],
	}, internalrpc.WithLogger(log))
	if err != nil {
		return bootstrap.Application{}, err
	}

	address := os.Getenv("PRESENCE_NATS_URL")
	if address == "" {
		return bootstrap.Application{}, errors.New("presence: PRESENCE_NATS_URL is required")
	}
	broker, err := nats.Connect(address, nats.Name("molotalk-presence"), nats.RetryOnFailedConnect(true), nats.MaxReconnects(-1))
	if err != nil {
		return bootstrap.Application{}, errors.New("presence: cannot open NATS connection")
	}
	client := redis.NewClient(options)
	module := presence.New(presence.Deps{
		States: redisstore.New(client), Chats: chatIDs{internalconnect.NewChatInternalServiceClient(chat)},
		Events: publisher{broker, idgen.NewSystem(clk), clk},
	})
	internalconnect.RegisterPresenceInternalServiceHandler(internal.Connect(), handlers{module: module})
	worker, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(presence.ExpiryInterval)
		defer ticker.Stop()
		for {
			select {
			case <-worker.Done():
				return
			case <-ticker.C:
				pass, stop := context.WithTimeout(worker, 3*time.Second)
				err := module.Expire(pass)
				stop()
				if err != nil && worker.Err() == nil {
					log.Write(logging.Record{Operation: "expire_presence", Result: logging.ResultError})
				}
			}
		}
	}()
	return bootstrap.Application{
		Internal: &bootstrap.Internal{Settings: settings, Server: internal},
		Register: func(routes *httpserver.Routes) error {
			server := rpc.NewServer()
			molotalkv1connect.RegisterPresenceServiceHandler(server, handlers{module: module, verify: verify})
			rpc.Mount(routes, server)
			return nil
		},
		Shutdown: func(ctx context.Context) error {
			cancel()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-done:
				broker.Close()
				return client.Close()
			}
		},
	}, nil
}

type chatIDs struct {
	client internalconnect.ChatInternalServiceClient
}

func (c chatIDs) ChatIDs(ctx context.Context, user string) ([]string, error) {
	res, err := c.client.GetUserChatIds(ctx, &internalv1.GetUserChatIdsRequest{UserId: user})
	if err != nil {
		return nil, err
	}
	return res.ChatIds, nil
}

type publisher struct {
	conn  *nats.Conn
	ids   idgen.IDGenerator
	clock clock.Clock
}

func (p publisher) PublishPresence(_ context.Context, status presence.Status) error {
	id, err := p.ids.NewID()
	if err != nil {
		return err
	}
	event := &v1.ServerEvent{EventId: id.String(), OccurredAt: timestamppb.New(p.clock.Now()),
		Event: &v1.ServerEvent_PresenceChanged{PresenceChanged: statusView(status)}}
	data, err := events.Encode(events.Publication{Audience: events.Audience{PresenceUserID: status.UserID}, Event: event})
	if err != nil {
		return err
	}
	return p.conn.Publish(events.Subject, data)
}

type handlers struct {
	module *presence.Module
	verify accesstoken.Verifier
}

func (h handlers) Heartbeat(ctx context.Context, r *internalv1.HeartbeatRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, rpcError(h.module.Heartbeat(ctx, presence.Connection{UserID: r.UserId, SessionID: r.SessionId, ConnectionID: r.ConnectionId}))
}
func (h handlers) Disconnect(ctx context.Context, r *internalv1.DisconnectRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, rpcError(h.module.Disconnect(ctx, presence.Connection{UserID: r.UserId, SessionID: r.SessionId, ConnectionID: r.ConnectionId}))
}

func statusView(s presence.Status) *v1.Presence {
	status := v1.PresenceStatus_PRESENCE_STATUS_OFFLINE
	if s.Online {
		status = v1.PresenceStatus_PRESENCE_STATUS_ONLINE
	}
	return &v1.Presence{UserId: s.UserID, Status: status}
}

func rpcError(err error) error {
	if err == nil {
		return nil
	}
	return connect.NewError(connect.CodeUnavailable, presence.ErrUnavailable.Error())
}
