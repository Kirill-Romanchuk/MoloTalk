package chat

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/oklog/ulid/v2"
)

var (
	ErrInvalidDialogInput = errors.New("invalid dialog request")
	ErrDialogNotFound     = errors.New("dialog or user not found")
	ErrDialogUnavailable  = errors.New("dialog storage unavailable")
)

const (
	DefaultDialogPageSize = 50
	MaxDialogPageSize     = 100
)

type Dialog struct {
	ID            string
	Kind          string
	Name          *string
	OwnerID       *string
	Members       []Member
	ActivityAt    time.Time
	ClosedAt      *time.Time
	LastMessageID *string
	UnreadCount   int32
}

type DirectDialogInput struct {
	ID        string
	ActorID   string
	PeerID    string
	PairKey   string
	CreatedAt time.Time
}

type DialogPosition struct {
	ActivityAt time.Time
	ID         string
}

type DialogPage struct {
	Dialogs    []Dialog
	NextCursor string
}

type DialogRepository interface {
	FindDirect(ctx context.Context, actorID, peerID string) (Dialog, error)
	CreateDirect(ctx context.Context, input DirectDialogInput) (Dialog, error)
	GetDialog(ctx context.Context, actorID, dialogID string) (Dialog, error)
	ListDialogs(ctx context.Context, actorID string, after *DialogPosition, limit int) ([]Dialog, error)
}

type DialogReadState struct {
	ChatID            string
	LastReadMessageID *string
	UnreadCount       int32
}

type DialogAccessRepository interface {
	IsMember(ctx context.Context, actorID, dialogID string) (bool, error)
	DialogReadStates(ctx context.Context, actorID string) ([]DialogReadState, error)
}

func (m *Module) CheckChatAccess(ctx context.Context, actorID, dialogID string, attachmentID *string) (bool, error) {
	if !validDialogID(actorID) || !validDialogID(dialogID) {
		return false, ErrInvalidDialogInput
	}
	if attachmentID != nil {
		// Attachment binding is a separate use case. Membership alone cannot grant access.
		return false, nil
	}
	if m.deps.Access == nil {
		return false, ErrDialogUnavailable
	}
	return m.deps.Access.IsMember(ctx, actorID, dialogID)
}

func (m *Module) GetUserChatIds(ctx context.Context, actorID string) ([]DialogReadState, error) {
	if !validDialogID(actorID) {
		return nil, ErrInvalidDialogInput
	}
	if m.deps.Access == nil {
		return nil, ErrDialogUnavailable
	}
	return m.deps.Access.DialogReadStates(ctx, actorID)
}

func (m *Module) CreateDirectChat(ctx context.Context, actorID, peerID string) (Dialog, error) {
	if !validDialogID(actorID) || !validDialogID(peerID) || actorID == peerID {
		return Dialog{}, ErrInvalidDialogInput
	}
	if m.deps.Dialogs == nil || m.deps.Clock == nil || m.deps.IDs == nil {
		return Dialog{}, ErrDialogUnavailable
	}
	existing, err := m.deps.Dialogs.FindDirect(ctx, actorID, peerID)
	if !errors.Is(err, ErrDialogNotFound) {
		return existing, err
	}

	id, err := m.deps.IDs.NewID()
	if err != nil {
		return Dialog{}, fmt.Errorf("%w: allocate dialog ID", ErrDialogUnavailable)
	}
	first, second := actorID, peerID
	if second < first {
		first, second = second, first
	}
	return m.deps.Dialogs.CreateDirect(ctx, DirectDialogInput{
		ID: id.String(), ActorID: actorID, PeerID: peerID,
		PairKey: "direct:" + first + ":" + second, CreatedAt: m.deps.Clock.Now(),
	})
}

func (m *Module) GetChat(ctx context.Context, actorID, dialogID string) (Dialog, error) {
	if !validDialogID(actorID) || !validDialogID(dialogID) {
		return Dialog{}, ErrInvalidDialogInput
	}
	if m.deps.Dialogs == nil {
		return Dialog{}, ErrDialogUnavailable
	}
	return m.deps.Dialogs.GetDialog(ctx, actorID, dialogID)
}

func (m *Module) ListChats(ctx context.Context, actorID string, requestedLimit *int, cursor string) (DialogPage, error) {
	limit := DefaultDialogPageSize
	if requestedLimit != nil {
		limit = *requestedLimit
	}
	if !validDialogID(actorID) || limit < 1 || limit > MaxDialogPageSize {
		return DialogPage{}, ErrInvalidDialogInput
	}
	if m.deps.Dialogs == nil {
		return DialogPage{}, ErrDialogUnavailable
	}
	var after *DialogPosition
	if cursor != "" {
		position, err := m.decodeDialogCursor(cursor, actorID, limit)
		if err != nil {
			return DialogPage{}, err
		}
		after = &position
	}

	dialogs, err := m.deps.Dialogs.ListDialogs(ctx, actorID, after, limit+1)
	if err != nil {
		return DialogPage{}, err
	}
	if len(dialogs) <= limit {
		return DialogPage{Dialogs: dialogs}, nil
	}

	last := dialogs[limit-1]
	next, err := m.encodeDialogCursor(dialogCursor{
		ActorID: actorID, Limit: limit,
		Position: DialogPosition{ActivityAt: last.ActivityAt, ID: last.ID},
	})
	if err != nil {
		return DialogPage{}, err
	}
	return DialogPage{Dialogs: dialogs[:limit], NextCursor: next}, nil
}

func validDialogID(id string) bool {
	value, err := ulid.ParseStrict(id)
	return err == nil && value.String() == id
}

type dialogCursor struct {
	ActorID  string
	Limit    int
	Position DialogPosition
}

func (m *Module) encodeDialogCursor(cursor dialogCursor) (string, error) {
	if len(m.deps.CursorKey) < sha256.Size {
		return "", ErrDialogUnavailable
	}
	data, err := json.Marshal(cursor)
	if err != nil {
		return "", ErrDialogUnavailable
	}
	signature := m.dialogCursorSignature(data)
	return base64.RawURLEncoding.EncodeToString(append(data, signature...)), nil
}

func (m *Module) decodeDialogCursor(value, actorID string, limit int) (DialogPosition, error) {
	if len(m.deps.CursorKey) < sha256.Size {
		return DialogPosition{}, ErrDialogUnavailable
	}
	if len(value) > 512 {
		return DialogPosition{}, ErrInvalidDialogInput
	}
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(decoded) <= sha256.Size {
		return DialogPosition{}, ErrInvalidDialogInput
	}
	data, signature := decoded[:len(decoded)-sha256.Size], decoded[len(decoded)-sha256.Size:]
	if !hmac.Equal(signature, m.dialogCursorSignature(data)) {
		return DialogPosition{}, ErrInvalidDialogInput
	}
	var cursor dialogCursor
	if err := json.Unmarshal(data, &cursor); err != nil || cursor.ActorID != actorID || cursor.Limit != limit ||
		!validDialogID(cursor.Position.ID) || cursor.Position.ActivityAt.IsZero() {
		return DialogPosition{}, ErrInvalidDialogInput
	}
	return cursor.Position, nil
}

func (m *Module) dialogCursorSignature(data []byte) []byte {
	mac := hmac.New(sha256.New, m.deps.CursorKey)
	_, _ = mac.Write(data)
	return mac.Sum(nil)
}
