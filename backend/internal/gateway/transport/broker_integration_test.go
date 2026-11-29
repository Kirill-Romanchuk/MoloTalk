//go:build integration

package transport_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
	"github.com/MoloTeam/MoloTalk/backend/internal/gateway/transport"
	"github.com/MoloTeam/MoloTalk/backend/internal/platform/events"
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
