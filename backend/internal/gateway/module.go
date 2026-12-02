// Package gateway owns the lifecycle and audience of live connections.
package gateway

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/MoloTeam/MoloTalk/backend/internal/platform/clock"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/idgen"
)

const (
	CloseInvalidToken = 4001
	CloseRevoked      = 4003
	CloseHeartbeat    = 4008
	CloseProtocol     = 1002
	CloseTooLarge     = 1009
	CloseRetry        = 1013
	CloseGoingAway    = 1001
)

type Session struct {
	ID        string
	AccountID string
	ExpiresAt time.Time
}

type AuthClient interface {
	CheckSession(context.Context, Session) (bool, error)
}

type ChatAccessClient interface {
	GetSnapshot(context.Context, string) (Snapshot, error)
	CheckAccess(ctx context.Context, chatID, accountID string) (bool, error)
}

type Snapshot struct {
	ChatIDs    []string
	ReadStates []ReadState
}

type ReadState struct {
	ChatID            string
	LastReadMessageID *string
	UnreadCount       int32
}

type Frame struct {
	Identify  *string
	Heartbeat bool
}

type Outbound struct {
	Ready        *Ready
	HeartbeatAck bool
	Event        []byte
}

type Ready struct {
	UserID string
	Snapshot
}

type Socket interface {
	Read(context.Context) (Frame, error)
	Write(context.Context, Outbound) error
	Close(code int)
}

type CloseError int

func (e CloseError) Error() string { return "gateway connection closed" }

type Event struct {
	ChatID         string
	RecipientID    string
	FormerMemberID string
	ProfileOwnerID string
	PresenceUserID string
	Payload        []byte
	subjectChats   []string
}

type Deps struct {
	Verify   func(string) (Session, error)
	Auth     AuthClient
	Chats    ChatAccessClient
	Clock    clock.Clock
	Presence PresenceClient
	IDs      idgen.IDGenerator
	Tick     func(time.Duration) (<-chan time.Time, func())
}

type Limits struct {
	IdentifyTimeout  time.Duration
	HeartbeatTimeout time.Duration
	SessionInterval  time.Duration
	RPCDeadline      time.Duration
	WriteDeadline    time.Duration
	QueueSize        int
}

// One ACK request may publish up to 100 individual receipts to an authorized connection.
const defaultQueueSize = 128

func DefaultLimits() Limits {
	return Limits{IdentifyTimeout: 5 * time.Second, HeartbeatTimeout: time.Minute,
		SessionInterval: 15 * time.Second, RPCDeadline: 2 * time.Second,
		WriteDeadline: 5 * time.Second, QueueSize: defaultQueueSize}
}

type Module struct {
	deps     Deps
	limits   Limits
	mu       sync.Mutex
	peers    map[*peer]struct{}
	active   sync.WaitGroup
	stopping bool
}

func New(deps Deps, limits Limits) *Module {
	if deps.Tick == nil {
		deps.Tick = func(interval time.Duration) (<-chan time.Time, func()) {
			ticker := time.NewTicker(interval)
			return ticker.C, ticker.Stop
		}
	}
	if deps.Presence != nil && deps.IDs == nil {
		deps.IDs = idgen.NewSystem(deps.Clock)
	}
	return &Module{deps: deps, limits: limits, peers: make(map[*peer]struct{})}
}

func (m *Module) Name() string { return "gateway" }

type authorization struct {
	session Session
	ctx     context.Context
	cancel  context.CancelFunc
}

type queued struct {
	owner *authorization
	frame Outbound
	event *Event
}

type peer struct {
	module *Module
	socket Socket
	ctx    context.Context
	cancel context.CancelCauseFunc
	queue  chan queued

	mu            sync.Mutex
	current       *authorization
	lastHeartbeat time.Time
	lastCheck     time.Time
}

func (m *Module) Serve(ctx context.Context, socket Socket) {
	ctx, cancel := context.WithCancelCause(ctx)
	p := &peer{module: m, socket: socket, ctx: ctx, cancel: cancel, queue: make(chan queued, m.limits.QueueSize)}
	m.mu.Lock()
	if m.stopping {
		m.mu.Unlock()
		cancel(nil)
		socket.Close(CloseGoingAway)
		return
	}
	m.active.Add(1)
	m.peers[p] = struct{}{}
	m.mu.Unlock()
	defer m.active.Done()
	defer func() {
		cancel(nil)
		m.mu.Lock()
		delete(m.peers, p)
		m.mu.Unlock()
	}()
	var workers sync.WaitGroup
	workers.Go(p.write)
	workers.Go(p.monitor)
	if probe, ok := socket.(probeSocket); ok && m.deps.Presence != nil {
		if id, err := m.deps.IDs.NewID(); err == nil {
			workers.Go(func() { p.watchPresence(probe, id.String()) })
		}
	}

	p.read()
	cancel(nil)
	workers.Wait()
	var code CloseError
	if !errors.As(context.Cause(ctx), &code) {
		code = CloseGoingAway
	}
	socket.Close(int(code))
}

func (m *Module) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	m.stopping = true
	for p := range m.peers {
		p.cancel(CloseError(CloseGoingAway))
	}
	m.mu.Unlock()

	done := make(chan struct{})
	go func() {
		m.active.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *peer) read() {
	first, cancel := context.WithTimeout(p.ctx, p.module.limits.IdentifyTimeout)
	frame, err := p.socket.Read(first)
	cancel()
	if err != nil {
		p.stopRead(err, CloseInvalidToken)
		return
	}
	if frame.Identify == nil {
		p.cancel(CloseError(CloseInvalidToken))
		return
	}
	if !p.identify(*frame.Identify) {
		return
	}
	for p.ctx.Err() == nil {
		frame, err := p.socket.Read(p.ctx)
		if err != nil {
			p.stopRead(err, CloseGoingAway)
			return
		}
		if frame.Identify != nil {
			if !p.identify(*frame.Identify) {
				return
			}
			continue
		}
		if frame.Heartbeat {
			p.mu.Lock()
			p.lastHeartbeat = p.module.deps.Clock.Now()
			p.offer(queued{owner: p.current, frame: Outbound{HeartbeatAck: true}})
			p.mu.Unlock()
		}
	}
}

func (p *peer) stopRead(err error, fallback CloseError) {
	var code CloseError
	if errors.As(err, &code) {
		p.cancel(code)
	} else {
		p.cancel(fallback)
	}
}

func (p *peer) identify(raw string) bool {
	m := p.module
	session, err := m.deps.Verify(raw)
	now := m.deps.Clock.Now()
	if err != nil || !now.Before(session.ExpiresAt) {
		p.cancel(CloseError(CloseInvalidToken))
		return false
	}
	p.mu.Lock()
	previous := p.current
	p.mu.Unlock()
	if previous != nil && (session.ID != previous.session.ID || session.AccountID != previous.session.AccountID) {
		p.cancel(CloseError(CloseInvalidToken))
		return false
	}
	ctx, cancel := context.WithTimeout(p.ctx, m.limits.RPCDeadline)
	active, err := m.deps.Auth.CheckSession(ctx, session)
	cancel()
	if err != nil {
		p.cancel(CloseError(CloseRetry))
		return false
	}
	if !active {
		p.cancel(CloseError(CloseRevoked))
		return false
	}
	ctx, cancel = context.WithTimeout(p.ctx, m.limits.RPCDeadline)
	snapshot, err := m.deps.Chats.GetSnapshot(ctx, session.AccountID)
	cancel()
	if err != nil {
		p.cancel(CloseError(CloseRetry))
		return false
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	now = m.deps.Clock.Now()
	if !now.Before(session.ExpiresAt) || p.ctx.Err() != nil {
		p.cancel(CloseError(CloseInvalidToken))
		return false
	}
	if previous != nil {
		previous.cancel()
	}
	for len(p.queue) > 0 {
		select {
		case <-p.queue:
		default:
		}
	}
	ctx, cancel = context.WithCancel(p.ctx)
	p.current = &authorization{session: session, ctx: ctx, cancel: cancel}
	p.lastCheck = now
	if previous == nil {
		p.lastHeartbeat = now
	}
	p.offer(queued{owner: p.current, frame: Outbound{Ready: &Ready{UserID: session.AccountID, Snapshot: snapshot}}})
	return true
}

func (event Event) subject() string {
	if event.PresenceUserID != "" {
		return event.PresenceUserID
	}
	return event.ProfileOwnerID
}

func (p *peer) sharesSubjectChat(ctx context.Context, event *Event, recipientID string) bool {
	for _, chatID := range event.subjectChats {
		allowed, err := p.module.deps.Chats.CheckAccess(ctx, chatID, recipientID)
		if err != nil || ctx.Err() != nil {
			return false
		}
		if !allowed {
			continue
		}
		allowed, err = p.module.deps.Chats.CheckAccess(ctx, chatID, event.subject())
		if err != nil || ctx.Err() != nil {
			return false
		}
		if allowed {
			return true
		}
	}
	return false
}

func (p *peer) offer(item queued) {
	select {
	case p.queue <- item:
	default:
		p.cancel(CloseError(CloseRetry))
	}
}

func (p *peer) write() {
	for {
		select {
		case <-p.ctx.Done():
			return
		case item := <-p.queue:
			if item.owner.ctx.Err() != nil || !p.module.deps.Clock.Now().Before(item.owner.session.ExpiresAt) {
				continue
			}
			if item.event != nil {
				if !p.allowed(item.owner, item.event) {
					continue
				}
				item.frame.Event = item.event.Payload
			}
			ctx, cancel := context.WithTimeout(context.WithoutCancel(item.owner.ctx), p.module.limits.WriteDeadline)
			err := p.socket.Write(ctx, item.frame)
			cancel()
			if err != nil && item.owner.ctx.Err() == nil {
				p.cancel(CloseError(CloseRetry))
				return
			}
		}
	}
}

func (p *peer) allowed(owner *authorization, event *Event) bool {
	ctx, cancel := context.WithTimeout(owner.ctx, p.module.limits.RPCDeadline)
	defer cancel()
	session := owner.session
	active, err := p.module.deps.Auth.CheckSession(ctx, session)
	if err != nil || ctx.Err() != nil {
		return false
	}
	if !active {
		p.stopCurrent(owner, CloseRevoked)
		return false
	}
	if event.subject() != "" && event.subject() != session.AccountID {
		return p.sharesSubjectChat(ctx, event, session.AccountID) && p.module.deps.Clock.Now().Before(session.ExpiresAt)
	}
	if event.ChatID == "" || event.FormerMemberID == session.AccountID {
		return p.module.deps.Clock.Now().Before(session.ExpiresAt)
	}
	allowed, err := p.module.deps.Chats.CheckAccess(ctx, event.ChatID, session.AccountID)
	return err == nil && ctx.Err() == nil && allowed && p.module.deps.Clock.Now().Before(session.ExpiresAt)
}

func (p *peer) stopCurrent(owner *authorization, code CloseError) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.current == owner {
		p.cancel(code)
	}
}

func (p *peer) monitor() {
	tick, stop := p.module.deps.Tick(time.Second)
	defer stop()
	for {
		select {
		case <-p.ctx.Done():
			return
		case <-tick:
			p.check()
		}
	}
}

func (p *peer) check() {
	now := p.module.deps.Clock.Now()
	p.mu.Lock()
	owner := p.current
	if owner == nil || p.ctx.Err() != nil {
		p.mu.Unlock()
		return
	}
	if !now.Before(owner.session.ExpiresAt) {
		p.cancel(CloseError(CloseInvalidToken))
	} else if now.Sub(p.lastHeartbeat) > p.module.limits.HeartbeatTimeout {
		p.cancel(CloseError(CloseHeartbeat))
	}
	if p.ctx.Err() != nil || now.Sub(p.lastCheck) < p.module.limits.SessionInterval {
		p.mu.Unlock()
		return
	}
	p.lastCheck = now
	p.mu.Unlock()

	ctx, cancel := context.WithTimeout(owner.ctx, p.module.limits.RPCDeadline)
	defer cancel()
	active, err := p.module.deps.Auth.CheckSession(ctx, owner.session)
	if err == nil && !active {
		p.stopCurrent(owner, CloseRevoked)
	}
}

// Publish places a vetted broker event in candidate queues. The writer checks
// session and current membership before transmitting it.
func (m *Module) Publish(event Event) {
	if event.subject() != "" {
		ctx, cancel := context.WithTimeout(context.Background(), m.limits.RPCDeadline)
		snapshot, err := m.deps.Chats.GetSnapshot(ctx, event.subject())
		if err == nil && ctx.Err() == nil {
			event.subjectChats = append([]string(nil), snapshot.ChatIDs...)
		}
		cancel()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for p := range m.peers {
		p.mu.Lock()
		if owner := p.current; owner != nil && p.ctx.Err() == nil &&
			(event.RecipientID == "" || event.RecipientID == owner.session.AccountID) &&
			(event.subject() == "" || event.subject() == owner.session.AccountID || len(event.subjectChats) != 0) {
			p.offer(queued{owner: owner, event: &event})
		}
		p.mu.Unlock()
	}
}
