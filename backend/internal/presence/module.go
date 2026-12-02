// Package presence owns the live-session aggregate and its visibility rules.
package presence

import (
	"context"
	"errors"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/MoloTeam/MoloTalk/backend/internal/platform/httpserver"
)

const LeaseTTL = 16 * time.Second
const ExpiryInterval = 4 * time.Second

var ErrUnavailable = errors.New("presence temporarily unavailable")

type Connection struct {
	UserID, SessionID, ConnectionID string
}

type Transition int

const (
	Unchanged Transition = 0
	Online    Transition = 1
	Offline   Transition = -1
)

type Status struct {
	UserID string
	Online bool
}

type StateStore interface {
	Renew(context.Context, Connection) (Transition, error)
	Disconnect(context.Context, Connection) (Transition, error)
	Online(context.Context, []string) ([]bool, error)
	Expire(context.Context, int64) ([]string, error)
}

type ChatAccessClient interface {
	ChatIDs(context.Context, string) ([]string, error)
}

type Publisher interface {
	PublishPresence(context.Context, Status) error
}

type Deps struct {
	States StateStore
	Chats  ChatAccessClient
	Events Publisher
}

type Module struct{ deps Deps }

func New(deps Deps) *Module                              { return &Module{deps: deps} }
func (m *Module) Name() string                           { return "presence" }
func (m *Module) Readiness() []httpserver.ReadinessCheck { return nil }

func (m *Module) Heartbeat(ctx context.Context, connection Connection) error {
	change, err := m.deps.States.Renew(ctx, connection)
	return m.handleTransition(ctx, connection.UserID, change, err)
}

func (m *Module) Disconnect(ctx context.Context, connection Connection) error {
	change, err := m.deps.States.Disconnect(ctx, connection)
	return m.handleTransition(ctx, connection.UserID, change, err)
}

func (m *Module) handleTransition(ctx context.Context, user string, change Transition, err error) error {
	if err != nil {
		return ErrUnavailable
	}
	if change != Unchanged {
		m.publish(ctx, Status{UserID: user, Online: change == Online})
	}
	return nil
}

func (m *Module) Expire(ctx context.Context) error {
	users, err := m.deps.States.Expire(ctx, 128)
	if err != nil {
		return ErrUnavailable
	}
	for _, user := range users {
		m.publish(ctx, Status{UserID: user})
	}
	return nil
}

func (m *Module) publish(ctx context.Context, status Status) {
	// Reconciliation is authoritative if NATS cannot publish a transition.
	if m.deps.Events != nil {
		_ = m.deps.Events.PublishPresence(ctx, status)
	}
}

func (m *Module) Get(ctx context.Context, viewer string, requested []string) ([]Status, error) {
	chatIDs, err := m.deps.Chats.ChatIDs(ctx, viewer)
	if err != nil {
		return nil, ErrUnavailable
	}
	viewerChats := make(map[string]struct{}, len(chatIDs))
	for _, id := range chatIDs {
		viewerChats[id] = struct{}{}
	}
	seen := make(map[string]struct{}, len(requested))
	ids := make([]string, 0, len(requested))
	for _, id := range requested {
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
	}

	visible := make([]bool, len(ids))
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(8)
	for i, id := range ids {
		if id == viewer {
			visible[i] = true
			continue
		}
		if len(viewerChats) != 0 {
			group.Go(func() error { return m.visibility(groupCtx, id, viewerChats, &visible[i]) })
		}
	}
	if err := group.Wait(); err != nil {
		return nil, ErrUnavailable
	}

	accessIDs := make([]string, 0, len(ids))
	for i, id := range ids {
		if visible[i] {
			accessIDs = append(accessIDs, id)
		}
	}
	if len(accessIDs) == 0 {
		return []Status{}, nil
	}
	online, err := m.deps.States.Online(ctx, accessIDs)
	if err != nil || len(online) != len(accessIDs) {
		return nil, ErrUnavailable
	}
	result := make([]Status, 0, len(accessIDs))
	for i, id := range accessIDs {
		result = append(result, Status{UserID: id, Online: online[i]})
	}
	return result, nil
}

func (m *Module) visibility(ctx context.Context, user string, viewerChats map[string]struct{}, visible *bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	chats, err := m.deps.Chats.ChatIDs(ctx, user)
	if err != nil {
		return err
	}
	for _, id := range chats {
		if _, shared := viewerChats[id]; shared {
			*visible = true
			break
		}
	}
	return nil
}
