// Кросс-языковая проверка Gateway: TypeScript декодирует кадр, собранный Go,
// и собирает кадр, который Go декодирует в своём тесте.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import test from "node:test";

import { create, fromBinary, toBinary } from "@bufbuild/protobuf";

import {
  GatewayEnvelopeSchema,
  MessageDeletedSchema,
  ReceiptUpdatedSchema,
  ServerEventSchema,
} from "../gen/molotalk/v1/gateway_pb.ts";

function readFixture(name) {
  return fs.readFileSync(path.resolve(import.meta.dirname, "../../testdata", name), "utf8").trim();
}

const fixture = readFixture("gateway-server-event.b64");
// gobco runs Go tests from a copy of the backend module, so the shared envelope fixture lives there.
const envelopeFixtures = JSON.parse(fs.readFileSync(
  new URL("../../../backend/internal/platform/rpc/testdata/gateway-envelope-cases.json", import.meta.url),
  "utf8",
));

function sampleEvent() {
  return create(ServerEventSchema, {
    eventId: "01ARZ3NDEKTSV4RRFFQ69G5FA1",
    occurredAt: { seconds: 1795000000n, nanos: 0 },
    event: {
      case: "messageDeleted",
      value: create(MessageDeletedSchema, {
        chatId: "01ARZ3NDEKTSV4RRFFQ69G5FA2",
        messageId: "01ARZ3NDEKTSV4RRFFQ69G5FA3",
        revision: 2,
      }),
    },
  });
}

test("TypeScript decodes and encodes the shared Go Gateway envelopes", async (t) => {
  const payloads = {
    identify: { case: "identify", value: { token: "token" } },
    heartbeat: { case: "heartbeat", value: {} },
    heartbeatAck: { case: "heartbeatAck", value: {} },
  };

  for (const fixture of envelopeFixtures) {
    await t.test(fixture.name, () => {
      const bytes = Uint8Array.from(Buffer.from(fixture.hex, "hex"));
      if (fixture.malformed) {
        assert.throws(() => fromBinary(GatewayEnvelopeSchema, bytes));
        return;
      }

      const decoded = fromBinary(GatewayEnvelopeSchema, bytes);
      assert.equal(decoded.payload.case, fixture.payload || undefined);
      const expectedPayload = payloads[fixture.payload];
      if (expectedPayload) {
        assert.deepEqual(decoded.payload, create(GatewayEnvelopeSchema, { payload: expectedPayload }).payload);
      }

      const event = decoded.payload.case === "serverEvent" ? decoded.payload.value : undefined;
      if (event) {
        assert.equal(event.event.case, fixture.event);
        assert.equal(event.eventId, "01ARZ3NDEKTSV4RRFFQ69G5FA1");
        assert.equal(event.occurredAt.seconds, 1795000000n);
        if (event.event.case === "messageDeleted") {
          assert.equal(event.event.value.revision, 2);
        }
      }
      const unknown = (event ?? decoded).$unknown ?? [];
      assert.deepEqual(unknown.map((field) => field.no), fixture.unknownTag ? [fixture.unknownTag] : []);
      const outbound = expectedPayload && !fixture.unknownTag
        ? create(GatewayEnvelopeSchema, { payload: expectedPayload })
        : decoded;
      assert.deepEqual(toBinary(GatewayEnvelopeSchema, outbound), bytes);
    });
  }
});

test("TypeScript decodes the Ready envelope produced by Go", () => {
  const bytes = Uint8Array.from(Buffer.from(readFixture("gateway-server-ready.b64"), "base64"));
  const decoded = fromBinary(GatewayEnvelopeSchema, bytes);
  assert.equal(decoded.payload.case, "ready");
  assert.equal(decoded.payload.value.userId, "01ARZ3NDEKTSV4RRFFQ69G5FA1");
  assert.deepEqual(decoded.payload.value.chatIds, ["01ARZ3NDEKTSV4RRFFQ69G5FA4", "01ARZ3NDEKTSV4RRFFQ69G5FA5"]);
  assert.equal(decoded.payload.value.readStates.length, 1);
  assert.equal(decoded.payload.value.readStates[0].chatId, decoded.payload.value.chatIds[0]);
  assert.equal(decoded.payload.value.readStates[0].lastReadMessageId, "01ARZ3NDEKTSV4RRFFQ69G5FA2");
  assert.equal(decoded.payload.value.readStates[0].unreadCount, 3);
  assert.deepEqual(toBinary(GatewayEnvelopeSchema, decoded), bytes);
});

test("TypeScript frame matches the fixture that Go decodes", () => {
  const event = sampleEvent();
  const expected = Buffer.from(fixture, "base64");
  const frame = create(GatewayEnvelopeSchema, { payload: { case: "serverEvent", value: event } });
  // Поле 5 и однобайтовая длина фиксированного payload.
  assert.ok(expected.length < 128);
  assert.deepEqual(Buffer.from(toBinary(GatewayEnvelopeSchema, frame)),
    Buffer.concat([Buffer.from([0x2a, expected.length]), expected]));
});

test("ServerEvent keeps exactly one event", () => {
  const event = sampleEvent();
  const decoded = fromBinary(ServerEventSchema, toBinary(ServerEventSchema, event));

  assert.equal(decoded.event.case, "messageDeleted");
  assert.equal(decoded.event.value.revision, 2);
  assert.equal(decoded.eventId, "01ARZ3NDEKTSV4RRFFQ69G5FA1");
});

test("ReceiptUpdated carries either summary or personal receipt", () => {
  const summary = create(ReceiptUpdatedSchema, {
    chatId: "01ARZ3NDEKTSV4RRFFQ69G5FA1",
    messageId: "01ARZ3NDEKTSV4RRFFQ69G5FA2",
    receiptSummary: { recipientCount: 2, deliveredCount: 2, readCount: 1, state: 3 },
  });

  const decoded = fromBinary(ReceiptUpdatedSchema, toBinary(ReceiptUpdatedSchema, summary));
  assert.ok(decoded.receiptSummary);
  assert.equal(decoded.receiptSummary.readCount, 1);
  assert.equal(decoded.receipt, undefined);

  const personal = create(ReceiptUpdatedSchema, {
    chatId: summary.chatId,
    messageId: summary.messageId,
    receipt: { messageId: summary.messageId, userId: "01ARZ3NDEKTSV4RRFFQ69G5FA3" },
  });
  const decodedPersonal = fromBinary(ReceiptUpdatedSchema, toBinary(ReceiptUpdatedSchema, personal));
  assert.equal(decodedPersonal.receiptSummary, undefined);
  assert.equal(decodedPersonal.receipt.userId, personal.receipt.userId);
  assert.equal(decodedPersonal.receipt.messageId, personal.messageId);
});
