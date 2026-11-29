import { create } from "@bufbuild/protobuf";
import { ReadySchema, ServerEventSchema, MessageDeletedSchema } from "@api/molotalk/v1/gateway_pb";
import { describe, expect, it } from "vitest";

import { createApp } from "../app/createApp";
import type { ServerFrame, SocketHandlers, SocketPort } from "./ports";
import { authApi, ready, sharedSession, testProfile } from "./test/authFixtures";

class FakeSocket implements SocketPort {
  handlers: SocketHandlers | undefined;
  unsubscribed = 0;

  connect(handlers: SocketHandlers) {
    this.handlers = handlers;
    return () => {
      this.unsubscribed += 1;
      this.handlers = undefined;
    };
  }

  frame(frame: ServerFrame) {
    this.handlers?.onFrame(frame);
  }

  open() {
    this.handlers?.onOpen?.();
  }

  close(code = 4001, reason = "replaced") {
    this.handlers?.onClose?.(code, reason);
  }

  fail() {
    this.handlers?.onError?.(new Error("socket failed"));
  }
}

function readyFrame(): ServerFrame {
  return {
    case: "ready",
    value: create(ReadySchema, { userId: "01ARZ3NDEKTSV4RRFFQ69G5FA1" }),
  };
}

function deletedEvent(): ServerFrame {
  return {
    case: "serverEvent",
    value: create(ServerEventSchema, {
      eventId: "01ARZ3NDEKTSV4RRFFQ69G5FA1",
      occurredAt: { seconds: 1795000000n, nanos: 0 },
      event: {
        case: "messageDeleted",
        value: create(MessageDeletedSchema, {
          chatId: "01ARZ3NDEKTSV4RRFFQ69G5FA4",
          messageId: "01ARZ3NDEKTSV4RRFFQ69G5FA2",
          revision: 2,
        }),
      },
    }),
  };
}

describe("actions", () => {
  it("stores a safe category when the API fails", async () => {
    let fail = false;
    const api = authApi({
      async getMe() {
        if (fail) {
          throw new Error("secret from dependency");
        }
        return testProfile;
      },
    });
    const app = createApp({ api, socket: new FakeSocket(), session: sharedSession(ready()).tab() });

    await app.actions.loadProfile();
    fail = true;
    await app.actions.loadProfile();

    expect(app.store.getState().error).toBe("profile_request_failed");
    expect(JSON.stringify(app.store.getState())).not.toContain("secret from dependency");
  });

  it("follows the socket lifecycle and applies frames", () => {
    const socket = new FakeSocket();
    const app = createApp({ api: authApi(), socket });

    app.actions.startRealtime();
    expect(app.store.getState().connection).toBe("connecting");

    socket.open();
    expect(app.store.getState().connection).toBe("open");

    socket.frame(readyFrame());
    expect(app.store.getState().connection).toBe("ready");

    socket.frame(deletedEvent());
    expect(app.store.getState().lastEventType).toBe("messageDeleted");

    socket.close(4008, "idle timeout");
    expect(app.store.getState().connection).toBe("closed");

    app.dispose();
    expect(socket.unsubscribed).toBe(1);
  });

  it("drops the subscription on dispose and ignores later frames", () => {
    const socket = new FakeSocket();
    const app = createApp({ api: authApi(), socket });

    app.actions.startRealtime();
    socket.frame(deletedEvent());
    app.dispose();

    socket.frame({
      case: "serverEvent",
      value: create(ServerEventSchema, {
        eventId: "01ARZ3NDEKTSV4RRFFQ69G5FA3",
        occurredAt: { seconds: 1795000001n, nanos: 0 },
        event: {
          case: "presenceChanged",
          value: { userId: "01ARZ3NDEKTSV4RRFFQ69G5FA4", status: 1 },
        },
      }),
    });

    expect(app.store.getState().lastEventType).toBe("messageDeleted");
    expect(app.store.getState().connection).toBe("closed");
  });

  it("stores a safe category for socket failures", () => {
    const socket = new FakeSocket();
    const app = createApp({ api: authApi(), socket });

    app.actions.startRealtime();
    socket.fail();

    expect(app.store.getState().error).toBe("socket_error");
  });

  it("selects a chat through the action layer", () => {
    const app = createApp({ api: authApi(), socket: new FakeSocket() });

    app.actions.selectChat("01ARZ3NDEKTSV4RRFFQ69G5FA5");

    expect(app.store.getState().selectedChatId).toBe("01ARZ3NDEKTSV4RRFFQ69G5FA5");
  });
});
