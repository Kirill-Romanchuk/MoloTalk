//go:build integration

package transport_test

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nats-io/nats.go"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
	chatdomain "github.com/MoloTeam/MoloTalk/backend/internal/chat"
	"github.com/MoloTeam/MoloTalk/backend/internal/chat/chatrpc"
	"github.com/MoloTeam/MoloTalk/backend/internal/gateway/transport"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/events"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/logging"
)

func natsAddress(t *testing.T) string {
	t.Helper()
	if address := os.Getenv("MOLOTALK_NATS_TEST_URL"); address != "" {
		return address
	}
	container, err := testcontainers.Run(t.Context(), "nats:2.11-alpine",
		testcontainers.WithExposedPorts("4222/tcp"),
		testcontainers.WithWaitStrategy(wait.ForListeningPort("4222/tcp")))
	testcontainers.CleanupContainer(t, container)
	if err != nil {
		t.Fatal(err)
	}
	address, err := container.Endpoint(t.Context(), "nats")
	if err != nil {
		t.Fatal(err)
	}
	return address
}

func TestNATSDeliversToCurrentAudienceOnBothGateways(t *testing.T) {
	address := natsAddress(t)
	publisher, err := nats.Connect(address)
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.Close()

	one, two := newApp(), newApp()
	defer one.server.Close()
	defer two.server.Close()
	for _, instance := range []*app{one, two} {
		broker, err := transport.OpenBroker(address, instance.module.Publish)
		if err != nil {
			t.Fatal(err)
		}
		defer broker.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		if err := broker.Check(ctx); err != nil {
			t.Fatal(err)
		}
	}
	a, b, other := open(t, one), open(t, two), open(t, two)
	identify(t, a, "alice")
	identify(t, b, "alice")
	identify(t, other, "bob")
	ready(t, a, alice)
	ready(t, b, alice)
	ready(t, other, bob)

	publish := func(id string) {
		t.Helper()
		payload, err := events.Encode(events.Publication{
			Audience: events.Audience{ChatID: chat},
			Event: &v1.ServerEvent{EventId: id, OccurredAt: timestamppb.Now(),
				Event: &v1.ServerEvent_MessageDeleted{MessageDeleted: &v1.MessageDeleted{
					ChatId: chat, MessageId: alice, Revision: 2,
				}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := publisher.Publish(events.Subject, payload); err != nil {
			t.Fatal(err)
		}
	}
	awaitEvent := func(connName string, frame *v1.GatewayEnvelope, err error, id string) {
		t.Helper()
		if err != nil || frame.GetServerEvent().GetEventId() != id {
			t.Fatalf("%s received %v, err %v", connName, frame, err)
		}
	}
	publish(alice)
	frame, err := recv(t, a)
	awaitEvent("first", frame, err, alice)
	frame, err = recv(t, b)
	awaitEvent("second", frame, err, alice)
	if unexpected, err := recv(t, other); err == nil {
		t.Fatalf("nonmember received %v", unexpected)
	}

	two.chats.allowBob.Store(true)
	contact := open(t, two)
	identify(t, contact, "bob")
	ready(t, contact, bob)
	profile, err := events.Encode(events.Publication{
		Audience: events.Audience{ProfileOwnerID: alice},
		Event: &v1.ServerEvent{EventId: chat, OccurredAt: timestamppb.Now(),
			Event: &v1.ServerEvent_ProfileChanged{ProfileChanged: &v1.PublicProfile{Id: alice, DisplayName: "Updated"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := publisher.Publish(events.Subject, profile); err != nil {
		t.Fatal(err)
	}
	for _, connection := range []*websocket.Conn{a, b, contact} {
		frame, err := recv(t, connection)
		awaitEvent("profile recipient", frame, err, chat)
		if got := frame.GetServerEvent().GetProfileChanged(); got.GetId() != alice || got.GetDisplayName() != "Updated" {
			t.Fatalf("incorrect public profile: %v", got)
		}
	}

	// Gateway two's open connection must stop receiving events when membership changes.
	two.chats.denied.Store(true)
	publish(bob)
	frame, err = recv(t, a)
	awaitEvent("first", frame, err, bob)
	if unexpected, err := recv(t, b); err == nil {
		t.Fatalf("former member received %v", unexpected)
	}

	one.auth.revoked.Store(true)
	publish(chat)
	closed(t, a, 4003)
}

func TestAddressedReceiptBatchReachesBothGateways(t *testing.T) {
	address := natsAddress(t)
	pub, err := chatrpc.OpenPublisher(address, logging.New(os.Stdout, "chat"))
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()

	one, two := newApp(), newApp()
	defer one.server.Close()
	defer two.server.Close()
	for _, instance := range []*app{one, two} {
		instance.chats.allowBob.Store(true)
		broker, err := transport.OpenBroker(address, instance.module.Publish)
		if err != nil {
			t.Fatal(err)
		}
		defer broker.Close()
	}
	a1, a2, b1, b2 := open(t, one), open(t, two), open(t, one), open(t, two)
	for _, c := range []*websocket.Conn{a1, a2} {
		identify(t, c, "alice")
		ready(t, c, alice)
	}
	for _, c := range []*websocket.Conn{b1, b2} {
		identify(t, c, "bob")
		ready(t, c, bob)
	}
	now := time.Now()
	events := make([]chatdomain.ReceiptEvent, 0, 2*chatdomain.MaxAcknowledgements)
	id := func(index int) string { return fmt.Sprintf("01ARZ3NDEKTSV4RRFFQ69G5%03d", index) }
	for i := range chatdomain.MaxAcknowledgements {
		message := id(i + 200)
		events = append(events, chatdomain.ReceiptEvent{ID: id(2 * i), RecipientID: alice, MessageID: message,
			Summary: &chatdomain.ReceiptSummary{Recipients: 1, Delivered: 1, Read: 1}},
			chatdomain.ReceiptEvent{ID: id(2*i + 1), RecipientID: bob, MessageID: message,
				Receipt: &chatdomain.Receipt{AccountID: bob, MessageID: message, DeliveredAt: &now, ReadAt: &now}})
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := pub.PublishReceipts(ctx, chat, now, events); err != nil {
		t.Fatal(err)
	}
	for _, example := range []struct {
		connection *websocket.Conn
		offset     int
	}{{a1, 0}, {a2, 0}, {b1, 1}, {b2, 1}} {
		for i := range chatdomain.MaxAcknowledgements {
			frame, err := recv(t, example.connection)
			if err != nil {
				t.Fatalf("frame %d offset %d: %v", i, example.offset, err)
			}
			event := frame.GetServerEvent()
			value := event.GetReceiptUpdated()
			want := events[2*i+example.offset]
			if event.GetEventId() != want.ID || value.GetMessageId() != want.MessageID ||
				(value.GetReceiptSummary() != nil) != (example.offset == 0) ||
				(example.offset == 1 && value.GetReceipt().GetUserId() != bob) {
				t.Fatalf("receipt sent to the wrong audience: %v", event)
			}
		}
	}
}
