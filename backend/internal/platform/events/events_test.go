package events_test

import (
	"testing"

	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/events"
)

const (
	chat  = "01ARZ3NDEKTSV4RRFFQ69G5FA1"
	user  = "01ARZ3NDEKTSV4RRFFQ69G5FA2"
	other = "01ARZ3NDEKTSV4RRFFQ69G5FA3"
)

func TestMembershipNotificationCannotGrantAccessToAnotherUser(t *testing.T) {
	publication := events.Publication{
		Audience: events.Audience{ChatID: chat, FormerMemberID: user},
		Event: &v1.ServerEvent{EventId: other, OccurredAt: timestamppb.Now(),
			Event: &v1.ServerEvent_MembershipChanged{MembershipChanged: &v1.MembershipChanged{ChatId: chat, UserId: user}}},
	}
	data, err := events.Encode(publication)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := events.Decode(data)
	if err != nil || decoded.Audience != publication.Audience {
		t.Fatalf("publication = %+v, error = %v", decoded, err)
	}
	publication.Audience.FormerMemberID = other
	if _, err := events.Encode(publication); err == nil {
		t.Fatal("allowed another user's notification")
	}
}

func TestReceiptAudienceMustMatchPersonalPayload(t *testing.T) {
	publication := events.Publication{
		Audience: events.Audience{ChatID: chat, RecipientID: user},
		Event: &v1.ServerEvent{EventId: other, OccurredAt: timestamppb.Now(),
			Event: &v1.ServerEvent_ReceiptUpdated{ReceiptUpdated: &v1.ReceiptUpdated{
				ChatId: chat, MessageId: other,
				Receipt: &v1.Receipt{MessageId: other, UserId: user},
			}}},
	}
	if _, err := events.Encode(publication); err != nil {
		t.Fatal(err)
	}
	for _, candidate := range []events.Audience{{ChatID: chat}, {ChatID: chat, RecipientID: other}, {ChatID: other, RecipientID: user}} {
		publication.Audience = candidate
		if _, err := events.Encode(publication); err == nil {
			t.Fatalf("accepted mismatched audience %+v", candidate)
		}
	}
}

func TestProfileAudienceMatchesPublicPayload(t *testing.T) {
	publication := events.Publication{
		Audience: events.Audience{ProfileOwnerID: user},
		Event: &v1.ServerEvent{EventId: other, OccurredAt: timestamppb.Now(),
			Event: &v1.ServerEvent_ProfileChanged{ProfileChanged: &v1.PublicProfile{Id: user, DisplayName: "Updated"}}},
	}
	payload, err := events.Encode(publication)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := events.Decode(payload)
	if err != nil || decoded.Audience != publication.Audience || decoded.Event.GetProfileChanged().GetDisplayName() != "Updated" {
		t.Fatalf("profile publication did not round trip: %v", err)
	}
	for _, audience := range []events.Audience{
		{}, {ProfileOwnerID: other}, {ProfileOwnerID: "invalid"},
		{RecipientID: user}, {ProfileOwnerID: user, RecipientID: user},
		{ProfileOwnerID: user, ChatID: chat}, {ProfileOwnerID: user, FormerMemberID: user},
	} {
		publication.Audience = audience
		if _, err := events.Encode(publication); err == nil {
			t.Fatalf("accepted invalid profile audience %+v", audience)
		}
	}
	publication.Audience = events.Audience{ProfileOwnerID: user}
	publication.Event.Event = &v1.ServerEvent_MessageDeleted{MessageDeleted: &v1.MessageDeleted{
		ChatId: chat, MessageId: other, Revision: 1,
	}}
	if _, err := events.Encode(publication); err == nil {
		t.Fatal("accepted profile audience for a chat event")
	}
}
