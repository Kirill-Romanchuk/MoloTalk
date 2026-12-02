package media

import (
	"context"
	"time"
)

type Reservation struct {
	ID, ChatID, AuthorID string
	AttachmentIDs        []string
}

type ReservationRepository interface {
	Reserve(context.Context, Reservation) ([]Attachment, error)
	Resolve(context.Context, string, bool, time.Time) error
}

func (m *Module) Reserve(ctx context.Context, request Reservation) ([]Attachment, error) {
	if m.deps.Reservations == nil {
		return nil, ErrUnavailable
	}
	return m.deps.Reservations.Reserve(ctx, request)
}

func (m *Module) Resolve(ctx context.Context, id string, confirm bool) error {
	if m.deps.Reservations == nil {
		return ErrUnavailable
	}
	return m.deps.Reservations.Resolve(ctx, id, confirm, m.deps.Clock.Now())
}
