package rpc_test

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"buf.build/go/protovalidate"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	molotalkv1 "github.com/MoloTeam/MoloTalk/backend/gen/molotalk/v1"
)

func TestGatewayEnvelopeFixtures(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile(filepath.Join("testdata", "gateway-envelope-cases.json"))
	if err != nil {
		t.Fatalf("read fixtures: %v", err)
	}
	var fixtures []struct {
		Name       string `json:"name"`
		Hex        string `json:"hex"`
		Payload    string `json:"payload"`
		Event      string `json:"event"`
		UnknownTag int    `json:"unknownTag"`
		Valid      bool   `json:"valid"`
		Malformed  bool   `json:"malformed"`
	}
	if err := json.Unmarshal(data, &fixtures); err != nil {
		t.Fatalf("decode fixtures: %v", err)
	}
	for _, fixture := range fixtures {
		t.Run(fixture.Name, func(t *testing.T) {
			wire, err := hex.DecodeString(fixture.Hex)
			if err != nil {
				t.Fatalf("decode hex fixture: %v", err)
			}
			var envelope molotalkv1.GatewayEnvelope
			err = proto.Unmarshal(wire, &envelope)
			if fixture.Malformed {
				if err == nil {
					t.Fatal("truncated frame was decoded successfully")
				}
				return
			}
			if err != nil {
				t.Fatalf("decode frame: %v", err)
			}

			message := envelope.ProtoReflect()
			var payload string
			if field := message.WhichOneof(message.Descriptor().Oneofs().ByName("payload")); field != nil {
				payload = field.JSONName()
			}
			if payload != fixture.Payload {
				t.Fatalf("payload = %q, want %q", payload, fixture.Payload)
			}
			if identify := envelope.GetIdentify(); identify != nil && identify.GetToken() != "token" {
				t.Fatalf("Identify token = %q, want fixture token", identify.GetToken())
			}

			unknown := message.GetUnknown()
			if event := envelope.GetServerEvent(); event != nil {
				reflected := event.ProtoReflect()
				var eventCase string
				if field := reflected.WhichOneof(reflected.Descriptor().Oneofs().ByName("event")); field != nil {
					eventCase = field.JSONName()
				}
				if eventCase != fixture.Event {
					t.Fatalf("event = %q, want %q", eventCase, fixture.Event)
				}
				if event.GetEventId() != "01ARZ3NDEKTSV4RRFFQ69G5FA1" || event.GetOccurredAt().GetSeconds() != 1795000000 {
					t.Fatal("event metadata differs from the fixture")
				}
				if deleted := event.GetMessageDeleted(); deleted != nil && deleted.GetRevision() != 2 {
					t.Fatalf("deleted message revision = %d, want 2", deleted.GetRevision())
				}
				unknown = reflected.GetUnknown()
			}
			if fixture.UnknownTag == 0 {
				if len(unknown) != 0 {
					t.Fatalf("unexpected unknown fields: %x", unknown)
				}
			} else {
				tag, kind, _ := protowire.ConsumeTag(unknown)
				if tag != protowire.Number(fixture.UnknownTag) || kind != protowire.BytesType {
					t.Fatalf("unknown field tag = %d (%v), want %d (bytes)", tag, kind, fixture.UnknownTag)
				}
			}
			if err := protovalidate.Validate(&envelope); (err == nil) != fixture.Valid {
				t.Fatalf("validation error = %v, want valid = %v", err, fixture.Valid)
			}

			// Build simple fixtures through the Go API. Round-trip frames with extensions.
			messageToEncode := &envelope
			if fixture.UnknownTag == 0 {
				switch fixture.Payload {
				case "identify":
					messageToEncode = &molotalkv1.GatewayEnvelope{
						Payload: &molotalkv1.GatewayEnvelope_Identify{Identify: &molotalkv1.Identify{Token: "token"}},
					}
				case "heartbeat":
					messageToEncode = &molotalkv1.GatewayEnvelope{
						Payload: &molotalkv1.GatewayEnvelope_Heartbeat{Heartbeat: &molotalkv1.Heartbeat{}},
					}
				case "heartbeatAck":
					messageToEncode = &molotalkv1.GatewayEnvelope{
						Payload: &molotalkv1.GatewayEnvelope_HeartbeatAck{HeartbeatAck: &molotalkv1.HeartbeatAck{}},
					}
				}
			}
			encoded, err := proto.Marshal(messageToEncode)
			if err != nil || !bytes.Equal(encoded, wire) {
				t.Fatalf("encode frame = %x, %v; want %x", encoded, err, wire)
			}
		})
	}
}

func TestServerEventRequiresExactlyOneEvent(t *testing.T) {
	t.Parallel()

	base := func() *molotalkv1.ServerEvent {
		return &molotalkv1.ServerEvent{
			EventId:    "01ARZ3NDEKTSV4RRFFQ69G5FA1",
			OccurredAt: timestamppb.New(time.Date(2026, time.November, 23, 9, 0, 0, 0, time.UTC)),
		}
	}

	if err := protovalidate.Validate(base()); err == nil {
		t.Fatal("event without payload is accepted")
	}

	deleted := base()
	deleted.Event = &molotalkv1.ServerEvent_MessageDeleted{MessageDeleted: &molotalkv1.MessageDeleted{
		ChatId:    "01ARZ3NDEKTSV4RRFFQ69G5FA2",
		MessageId: "01ARZ3NDEKTSV4RRFFQ69G5FA3",
		Revision:  1,
	}}
	if err := protovalidate.Validate(deleted); err != nil {
		t.Fatalf("message deleted event is rejected: %v", err)
	}

	created := base()
	created.Event = &molotalkv1.ServerEvent_MessageCreated{MessageCreated: &molotalkv1.Message{
		Id:              "01ARZ3NDEKTSV4RRFFQ69G5FA4",
		ChatId:          "01ARZ3NDEKTSV4RRFFQ69G5FA2",
		AuthorId:        "01ARZ3NDEKTSV4RRFFQ69G5FA1",
		ClientMessageId: "01ARZ3NDEKTSV4RRFFQ69G5FA5",
		Revision:        1,
		CreatedAt:       timestamppb.New(time.Date(2026, time.November, 23, 9, 0, 0, 0, time.UTC)),
	}}
	if err := protovalidate.Validate(created); err != nil {
		t.Fatalf("message created event is rejected: %v", err)
	}
}

func TestReceiptUpdatedAcceptsExactlyOnePayload(t *testing.T) {
	t.Parallel()

	summary := &molotalkv1.ReceiptUpdated{
		ChatId:         "01ARZ3NDEKTSV4RRFFQ69G5FA1",
		MessageId:      "01ARZ3NDEKTSV4RRFFQ69G5FA2",
		ReceiptSummary: &molotalkv1.ReceiptSummary{RecipientCount: 2, DeliveredCount: 2, ReadCount: 1, State: molotalkv1.ReceiptState_RECEIPT_STATE_READ},
	}
	if err := protovalidate.Validate(summary); err != nil {
		t.Fatalf("summary payload is rejected: %v", err)
	}

	receipt := &molotalkv1.ReceiptUpdated{
		ChatId:    "01ARZ3NDEKTSV4RRFFQ69G5FA1",
		MessageId: "01ARZ3NDEKTSV4RRFFQ69G5FA2",
		Receipt:   &molotalkv1.Receipt{MessageId: "01ARZ3NDEKTSV4RRFFQ69G5FA2", UserId: "01ARZ3NDEKTSV4RRFFQ69G5FA3"},
	}
	if err := protovalidate.Validate(receipt); err != nil {
		t.Fatalf("receipt payload is rejected: %v", err)
	}

	both := &molotalkv1.ReceiptUpdated{
		ChatId:         "01ARZ3NDEKTSV4RRFFQ69G5FA1",
		MessageId:      "01ARZ3NDEKTSV4RRFFQ69G5FA2",
		ReceiptSummary: &molotalkv1.ReceiptSummary{RecipientCount: 2, DeliveredCount: 2, ReadCount: 1, State: molotalkv1.ReceiptState_RECEIPT_STATE_READ},
		Receipt:        &molotalkv1.Receipt{MessageId: "01ARZ3NDEKTSV4RRFFQ69G5FA2", UserId: "01ARZ3NDEKTSV4RRFFQ69G5FA3"},
	}
	if err := protovalidate.Validate(both); err == nil {
		t.Fatal("receipt with both payloads is accepted")
	}

	none := &molotalkv1.ReceiptUpdated{
		ChatId:    "01ARZ3NDEKTSV4RRFFQ69G5FA1",
		MessageId: "01ARZ3NDEKTSV4RRFFQ69G5FA2",
	}
	if err := protovalidate.Validate(none); err == nil {
		t.Fatal("receipt without payload is accepted")
	}
}

func TestGatewayEnumAndProfileRules(t *testing.T) {
	t.Parallel()

	invalidKind := &molotalkv1.Chat{Id: "01ARZ3NDEKTSV4RRFFQ69G5FA1", Kind: molotalkv1.ChatKind_CHAT_KIND_UNSPECIFIED}
	if err := protovalidate.Validate(invalidKind); err == nil {
		t.Fatal("enum zero value is accepted")
	}

	validKind := &molotalkv1.Chat{Id: "01ARZ3NDEKTSV4RRFFQ69G5FA1", Kind: molotalkv1.ChatKind_CHAT_KIND_GROUP}
	if err := protovalidate.Validate(validKind); err != nil {
		t.Fatalf("valid kind is rejected: %v", err)
	}

	if field := (&molotalkv1.PublicProfile{}).ProtoReflect().Descriptor().Fields().ByName("identifier"); field != nil {
		t.Fatal("PublicProfile exposes identifier")
	}
}
