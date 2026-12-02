// Package events defines the shared, typed publication format for NATS Core.
package events

import (
	"encoding/json"
	"errors"

	"buf.build/go/protovalidate"
	"github.com/oklog/ulid/v2"
	"google.golang.org/protobuf/proto"

	v1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
)

const Subject = "molotalk.events.v1"
const MaxSize = 256 * 1024

type Audience struct {
	ChatID         string `json:"chatId,omitempty"`
	RecipientID    string `json:"recipientId,omitempty"`
	FormerMemberID string `json:"formerMemberId,omitempty"`
	ProfileOwnerID string `json:"profileOwnerId,omitempty"`
	PresenceUserID string `json:"presenceUserId,omitempty"`
}

type Publication struct {
	Audience Audience
	Event    *v1.ServerEvent
}

type wire struct {
	Version  int      `json:"version"`
	Audience Audience `json:"audience"`
	Event    []byte   `json:"event"`
}

func Encode(publication Publication) ([]byte, error) {
	if err := publication.validate(); err != nil {
		return nil, err
	}
	event, err := proto.Marshal(publication.Event)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(wire{Version: 1, Audience: publication.Audience, Event: event})
	if len(data) > MaxSize {
		return nil, errors.New("event publication exceeds the size limit")
	}
	return data, err
}

func Decode(data []byte) (Publication, error) {
	if len(data) > MaxSize {
		return Publication{}, errors.New("event publication exceeds the size limit")
	}
	var message wire
	if err := json.Unmarshal(data, &message); err != nil || message.Version != 1 {
		return Publication{}, errors.New("unknown or invalid event publication")
	}
	event := &v1.ServerEvent{}
	if err := proto.Unmarshal(message.Event, event); err != nil {
		return Publication{}, errors.New("invalid event payload")
	}
	p := Publication{Audience: message.Audience, Event: event}
	return p, p.validate()
}

func (p Publication) validate() error {
	if p.Event == nil || protovalidate.Validate(p.Event) != nil {
		return errors.New("invalid server event")
	}
	for _, id := range [...]string{p.Audience.ChatID, p.Audience.RecipientID, p.Audience.FormerMemberID, p.Audience.ProfileOwnerID, p.Audience.PresenceUserID} {
		if id == "" {
			continue
		}
		parsed, err := ulid.ParseStrict(id)
		if err != nil || parsed.String() != id {
			return errors.New("invalid event audience")
		}
	}
	var chatID, affected, profileOwner, presenceUser string
	var personal bool
	switch event := p.Event.Event.(type) {
	case *v1.ServerEvent_MessageCreated:
		chatID = event.MessageCreated.GetChatId()
	case *v1.ServerEvent_MessageUpdated:
		chatID = event.MessageUpdated.GetChatId()
	case *v1.ServerEvent_MessageDeleted:
		chatID = event.MessageDeleted.GetChatId()
	case *v1.ServerEvent_ChatChanged:
		chatID = event.ChatChanged.GetId()
	case *v1.ServerEvent_MembershipChanged:
		chatID, affected = event.MembershipChanged.GetChatId(), event.MembershipChanged.GetUserId()
	case *v1.ServerEvent_ReceiptUpdated:
		chatID = event.ReceiptUpdated.GetChatId()
		personal = true
		if receipt := event.ReceiptUpdated.GetReceipt(); receipt != nil && p.Audience.RecipientID != receipt.GetUserId() {
			return errors.New("receipt audience does not match the receipt user")
		}
	case *v1.ServerEvent_ProfileChanged:
		profileOwner = event.ProfileChanged.GetId()
	case *v1.ServerEvent_PresenceChanged:
		presenceUser = event.PresenceChanged.GetUserId()
	default:
		return errors.New("unknown server event")
	}
	if p.Audience.ChatID != chatID || p.Audience.ProfileOwnerID != profileOwner || p.Audience.PresenceUserID != presenceUser || personal != (p.Audience.RecipientID != "") ||
		(p.Audience.FormerMemberID != "" && p.Audience.FormerMemberID != affected) {
		return errors.New("event audience does not match the payload")
	}
	return nil
}
