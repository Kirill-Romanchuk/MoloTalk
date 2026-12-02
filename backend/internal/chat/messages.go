package chat

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const MaxTextLength = 4096

var (
	ErrInvalidMessageInput = errors.New("invalid message request")
	ErrMessageConflict     = errors.New("message key already used for a different command")
	ErrAttachmentsPending  = errors.New("the attachments are not available for this message")
	ErrChatClosed          = errors.New("chat is closed")
)

type SendTextCommand struct {
	ActorID, ChatID, ClientID, Text string
	AttachmentIDs                   []string
}

type TextInsert struct {
	Message
	RequestHash string
}

type TextRepository interface {
	SaveText(context.Context, TextInsert) (message Message, created bool, err error)
	ReadMessages(context.Context, HistoryPosition) ([]Message, error)
	EditText(context.Context, TextEdit) (message Message, changed bool, err error)
	DeleteText(context.Context, MessageTarget, time.Time) (message Message, changed bool, err error)
}

type MessageEvents interface {
	PublishMessage(context.Context, MessageEvent) error
}

type HistoryMode string

const (
	HistoryLatest HistoryMode = "latest"
	HistoryBefore HistoryMode = "before"
	HistoryAfter  HistoryMode = "after"
	HistoryRange  HistoryMode = "range"
)

type HistoryRequest struct {
	ChatID           string
	Mode             *HistoryMode
	From, To, Cursor *string
	Limit            *int
}

type HistoryPosition struct {
	ActorID, ChatID string
	Mode            HistoryMode
	From, To        string
	Last            string
	Limit           int
}

func (p HistoryPosition) Descending() bool {
	return p.Mode == HistoryLatest || p.Mode == HistoryBefore
}

type MessagePage struct {
	Messages []Message
	Cursor   string
}

func (m *Module) SendMessage(ctx context.Context, input SendTextCommand) (Message, error) {
	if !validDialogID(input.ActorID) || !validDialogID(input.ChatID) || !validDialogID(input.ClientID) {
		return Message{}, ErrInvalidMessageInput
	}
	if !validMessageText(input.Text) || !validAttachmentIDs(input.AttachmentIDs) ||
		(strings.TrimSpace(input.Text) == "" && len(input.AttachmentIDs) == 0) {
		return Message{}, ErrInvalidMessageInput
	}
	if m.deps.Texts == nil || m.deps.IDs == nil || m.deps.Clock == nil {
		return Message{}, ErrDialogUnavailable
	}
	id, err := m.deps.IDs.NewID()
	if err != nil {
		return Message{}, ErrDialogUnavailable
	}
	// A typed representation keeps the fingerprint stable when optional payloads are added.
	body, err := json.Marshal(struct {
		Version     int
		Text        string
		Attachments []string
	}{Version: 1, Text: input.Text, Attachments: append([]string{}, input.AttachmentIDs...)})
	if err != nil {
		return Message{}, ErrDialogUnavailable
	}
	hash := sha256.Sum256(body)
	message := TextInsert{
		Message: Message{ID: id.String(), ChatID: input.ChatID, Author: input.ActorID,
			ClientID: input.ClientID, Body: input.Text, Version: 1, CreatedAt: m.deps.Clock.Now()},
		RequestHash: hex.EncodeToString(hash[:]),
	}
	if len(input.AttachmentIDs) != 0 {
		return m.sendWithAttachments(ctx, message, input.AttachmentIDs)
	}
	result, created, err := m.deps.Texts.SaveText(ctx, message)
	if err != nil {
		return Message{}, err
	}
	if created {
		m.publishMessage(ctx, MessageCreated, result)
	}
	return result, nil
}

func validAttachmentIDs(ids []string) bool {
	if len(ids) > 5 {
		return false
	}
	for i, id := range ids {
		if !validDialogID(id) || slices.Contains(ids[:i], id) {
			return false
		}
	}
	return true
}

func validMessageText(text string) bool {
	return utf8.ValidString(text) && utf8.RuneCountInString(text) <= MaxTextLength && !strings.ContainsRune(text, 0)
}

func (m *Module) GetMessages(ctx context.Context, actor string, request HistoryRequest) (MessagePage, error) {
	if !validDialogID(actor) || !validDialogID(request.ChatID) {
		return MessagePage{}, ErrInvalidMessageInput
	}
	limit := DefaultDialogPageSize
	if request.Limit != nil {
		limit = *request.Limit
	}
	if limit < 1 || limit > MaxDialogPageSize {
		return MessagePage{}, ErrInvalidMessageInput
	}
	if m.deps.Texts == nil {
		return MessagePage{}, ErrDialogUnavailable
	}

	position := HistoryPosition{ActorID: actor, ChatID: request.ChatID, Mode: HistoryLatest, Limit: limit}
	if request.Cursor != nil {
		if request.Mode != nil || request.From != nil || request.To != nil {
			return MessagePage{}, ErrInvalidMessageInput
		}
		decoded, err := m.decodeHistoryCursor(*request.Cursor)
		if err != nil {
			return MessagePage{}, err
		}
		if decoded.ActorID != actor || decoded.ChatID != request.ChatID || decoded.Limit != limit {
			return MessagePage{}, ErrInvalidMessageInput
		}
		position = decoded
	} else if err := applyHistoryBounds(&position, request); err != nil {
		return MessagePage{}, err
	}

	fetch := position
	fetch.Limit++
	result, err := m.deps.Texts.ReadMessages(ctx, fetch)
	if err != nil {
		return MessagePage{}, err
	}
	var next string
	if len(result) > limit {
		result = result[:limit]
		position.Last = result[len(result)-1].ID
		next, err = m.encodeHistoryCursor(position)
		if err != nil {
			return MessagePage{}, err
		}
	}
	if position.Descending() {
		slices.Reverse(result)
	}
	return MessagePage{Messages: result, Cursor: next}, nil
}

func applyHistoryBounds(position *HistoryPosition, request HistoryRequest) error {
	if request.Mode != nil {
		position.Mode = *request.Mode
	}
	switch position.Mode {
	case HistoryLatest:
		if request.From != nil || request.To != nil {
			return ErrInvalidMessageInput
		}
	case HistoryBefore:
		if request.From != nil || request.To == nil || !validDialogID(*request.To) {
			return ErrInvalidMessageInput
		}
		position.To = *request.To
	case HistoryAfter:
		if request.To != nil || request.From == nil || !validDialogID(*request.From) {
			return ErrInvalidMessageInput
		}
		position.From = *request.From
	case HistoryRange:
		if request.From == nil || request.To == nil || !validDialogID(*request.From) ||
			!validDialogID(*request.To) || *request.From > *request.To {
			return ErrInvalidMessageInput
		}
		position.From, position.To = *request.From, *request.To
	default:
		return ErrInvalidMessageInput
	}
	return nil
}

func (m *Module) encodeHistoryCursor(position HistoryPosition) (string, error) {
	if len(m.deps.CursorKey) < sha256.Size {
		return "", ErrDialogUnavailable
	}
	data, err := json.Marshal(position)
	if err != nil {
		return "", ErrDialogUnavailable
	}
	return base64.RawURLEncoding.EncodeToString(append(data, m.historySignature(data)...)), nil
}

func (m *Module) decodeHistoryCursor(value string) (HistoryPosition, error) {
	if len(m.deps.CursorKey) < sha256.Size {
		return HistoryPosition{}, ErrDialogUnavailable
	}
	if len(value) > 512 {
		return HistoryPosition{}, ErrInvalidMessageInput
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil || len(decoded) <= sha256.Size {
		return HistoryPosition{}, ErrInvalidMessageInput
	}
	data, signature := decoded[:len(decoded)-sha256.Size], decoded[len(decoded)-sha256.Size:]
	var position HistoryPosition
	if !hmac.Equal(signature, m.historySignature(data)) || json.Unmarshal(data, &position) != nil ||
		!validDialogID(position.Last) {
		return HistoryPosition{}, ErrInvalidMessageInput
	}
	return position, nil
}

func (m *Module) historySignature(data []byte) []byte {
	mac := hmac.New(sha256.New, m.deps.CursorKey)
	_, _ = mac.Write([]byte("chat-message-history:v1\x00"))
	_, _ = mac.Write(data)
	return mac.Sum(nil)
}
