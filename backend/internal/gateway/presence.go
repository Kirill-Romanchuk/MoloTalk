package gateway

import (
	"context"
	"time"
)

const presenceProbeInterval = 4 * time.Second
const presenceProbeTimeout = 2 * time.Second

type PresenceClient interface {
	Renew(context.Context, Session, string) error
	Disconnect(context.Context, Session, string) error
}

type probeSocket interface{ Ping(context.Context) error }

func (p *peer) watchPresence(socket probeSocket, connectionID string) {
	presence := p.module.deps.Presence
	ticks, stop := p.module.deps.Tick(presenceProbeInterval)
	defer stop()
	defer func() {
		p.mu.Lock()
		current := p.current
		p.mu.Unlock()
		if current == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(p.ctx), presenceProbeTimeout)
		defer cancel()
		_ = presence.Disconnect(ctx, current.session, connectionID)
	}()
	for {
		select {
		case <-p.ctx.Done():
			return
		case _, ok := <-ticks:
			if !ok {
				return
			}
		}
		p.mu.Lock()
		current := p.current
		p.mu.Unlock()
		if current == nil || current.ctx.Err() != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(p.ctx, presenceProbeTimeout)
		err := socket.Ping(ctx)
		cancel()
		if err != nil || current.ctx.Err() != nil || !p.module.deps.Clock.Now().Before(current.session.ExpiresAt) {
			continue
		}
		ctx, cancel = context.WithTimeout(current.ctx, presenceProbeTimeout)
		active, err := p.module.deps.Auth.CheckSession(ctx, current.session)
		if err == nil && active && ctx.Err() == nil {
			_ = presence.Renew(ctx, current.session, connectionID)
		}
		cancel()
	}
}
