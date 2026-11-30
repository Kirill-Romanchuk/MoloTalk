import { create } from "@bufbuild/protobuf";
import { ReadySchema, ServerEventSchema, MessageDeletedSchema, PublicProfileSchema } from "@api/molotalk/v1/gateway_pb";
import { afterEach, describe, expect, it, vi } from "vitest";

import { createApp, type CreateAppOptions } from "../app/createApp";
import type { ClientFrame, ServerFrame, SocketHandlers, SocketPort } from "./ports";
import { authApi, deferred, ready, sharedSession, testProfile, testTime, testTokens } from "./test/authFixtures";

class FakeSocket implements SocketPort {
  handlers?: SocketHandlers;
  connects = 0;
  unsubscribed = 0;
  send = vi.fn<(frame: ClientFrame) => void>();

  connect(handlers: SocketHandlers) {
    this.connects += 1;
    this.handlers = handlers;
    return () => {
      this.unsubscribed += 1;
      this.handlers = undefined;
    };
  }
}

function readyFrame(): ServerFrame {
  return { case: "ready", value: create(ReadySchema, { userId: testProfile.id }) };
}

function deletedEvent(revision: number, eventId = "event"): ServerFrame {
  return {
    case: "serverEvent",
    value: create(ServerEventSchema, {
      eventId,
      event: { case: "messageDeleted", value: create(MessageDeletedSchema, { messageId: "message", revision }) },
    }),
  };
}

function profileEvent(eventId: string): ServerFrame {
  return {
    case: "serverEvent",
    value: create(ServerEventSchema, { eventId, event: {
      case: "profileChanged", value: create(PublicProfileSchema, { id: testProfile.id, displayName: "Stale payload" }),
    } }),
  };
}

const apps: ReturnType<typeof createApp>[] = [];

function makeApp(options: CreateAppOptions = {}) {
  const socket = new FakeSocket();
  const listChats = vi.fn(async () => ({ chats: [] }));
  const app = createApp({
    api: authApi(), socket, session: sharedSession(ready()).tab(),
    dialogApi: {
      listChats,
      getChat: async (id) => ({ id, title: "Chat", kind: "direct" }),
      searchUsers: async () => [],
      createDirectChat: async () => ({ id: "chat", title: "Chat", kind: "direct" }),
    },
    ...options,
  });
  apps.push(app);
  return { app, socket, listChats };
}

afterEach(() => {
  for (const app of apps.splice(0)) app.dispose();
  vi.useRealTimers();
});

describe("actions", () => {
  it("stores a safe category when the API fails", async () => {
    let fail = false;
    const { app } = makeApp({ api: authApi({
      async getMe() {
        if (fail) throw new Error("secret from dependency");
        return testProfile;
      },
    }) });
    await app.actions.loadProfile();
    fail = true;
    await app.actions.loadProfile();
    expect(app.store.getState().error).toBe("profile_request_failed");
    expect(JSON.stringify(app.store.getState())).not.toContain("secret from dependency");
  });

  it("identifies one authenticated tab and reconciles on Ready and unknown variants", async () => {
    const { app, socket, listChats } = makeApp();
    app.dialogActions.observeDialogs();
    app.start();
    await vi.waitFor(() => expect(socket.handlers).toBeDefined());
    expect(app.store.getState().connection).toBe("connecting");
    socket.handlers?.onOpen?.();
    expect(socket.send).toHaveBeenLastCalledWith(expect.objectContaining({
      case: "identify", value: expect.objectContaining({ token: testTokens.accessToken }),
    }));
    expect(app.store.getState().connection).toBe("open");
    expect(listChats).not.toHaveBeenCalled();
    socket.handlers?.onFrame(readyFrame());
    expect(app.store.getState().connection).toBe("ready");
    expect(listChats).toHaveBeenCalledTimes(1);
    socket.handlers?.onUnknown?.();
    await vi.waitFor(() => expect(listChats).toHaveBeenCalledTimes(2));

    app.actions.selectChat("chat");
    app.actions.startRealtime();
    expect(app.store.getState().selectedChatId).toBe("chat");
    expect(socket.connects).toBe(1);
  });

  it("discards duplicate, stale and old-connection events", async () => {
    const { app, socket, listChats } = makeApp();
    app.dialogActions.observeDialogs();
    app.start();
    await vi.waitFor(() => expect(socket.handlers).toBeDefined());
    const listener = socket.handlers;
    listener?.onOpen?.();
    listener?.onFrame(readyFrame());
    listener?.onFrame(deletedEvent(2));
    listener?.onFrame(deletedEvent(2));
    listener?.onFrame(deletedEvent(1, "other"));
    await vi.waitFor(() => expect(listChats).toHaveBeenCalledTimes(2));
    expect(app.store.getState().lastEventType).toBe("messageDeleted");
    app.dispose();
    listener?.onFrame(deletedEvent(3, "later"));
    expect(listChats).toHaveBeenCalledTimes(2);
    expect(app.store.getState().connection).toBe("closed");
  });

  it("coalesces profile signals during a read and polls even when a frame is lost", async () => {
    vi.useFakeTimers();
    vi.spyOn(document, "hidden", "get").mockReturnValue(false);
    let remote = testProfile;
    const getMe = vi.fn(async () => remote);
    const { app, socket } = makeApp({
      api: authApi({ getMe, logout: async () => {} }),
      receiptApi: {
        confirmDelivery: async () => {}, markRead: async () => ({ chatId: "chat", unreadCount: 0 }), getReadStates: async () => [],
      },
    });
    app.start();
    await vi.advanceTimersByTimeAsync(0);
    const stopObserving = app.actions.observeProfile();
    await vi.advanceTimersByTimeAsync(0);
    socket.handlers?.onOpen?.();
    socket.handlers?.onFrame(readyFrame());
    await vi.advanceTimersByTimeAsync(0);
    const baseline = getMe.mock.calls.length;
    const old = deferred<typeof testProfile>();
    getMe.mockImplementationOnce(() => old.promise);
    socket.handlers?.onFrame(profileEvent("first"));
    await vi.advanceTimersByTimeAsync(0);
    expect(getMe).toHaveBeenCalledTimes(baseline + 1);
    remote = { ...testProfile, displayName: "Latest from API" };
    socket.handlers?.onFrame(profileEvent("second"));
    socket.handlers?.onFrame(profileEvent("second"));
    expect(getMe).toHaveBeenCalledTimes(baseline + 1);
    old.resolve(testProfile);
    await vi.advanceTimersByTimeAsync(0);
    expect(getMe).toHaveBeenCalledTimes(baseline + 2);
    expect(app.store.getState().profile).toEqual(remote);

    remote = { ...remote, displayName: "Frame lost" };
    socket.handlers?.onFrame(profileEvent("second"));
    await vi.advanceTimersByTimeAsync(29_999);
    expect(app.store.getState().profile?.displayName).toBe("Latest from API");
    await vi.advanceTimersByTimeAsync(1);
    expect(app.store.getState().profile?.displayName).toBe("Frame lost");

    const closedRead = deferred<typeof testProfile>();
    getMe.mockImplementationOnce(() => closedRead.promise);
    document.dispatchEvent(new Event("visibilitychange"));
    await vi.advanceTimersByTimeAsync(0);
    stopObserving();
    closedRead.resolve({ ...testProfile, displayName: "After unmount" });
    await vi.advanceTimersByTimeAsync(0);
    expect(app.store.getState().profile?.displayName).toBe("Frame lost");
    const count = getMe.mock.calls.length;
    await app.actions.logout();
    await vi.advanceTimersByTimeAsync(60_000);
    expect(getMe).toHaveBeenCalledTimes(count);
    expect(app.store.getState().profile).toBeNull();
    vi.restoreAllMocks();
  });

  it("refreshes on 4001, reconnects with backoff and clears a revoked session on 4003", async () => {
    vi.useFakeTimers();
    const refreshToken = vi.fn(async () => ({ ...testTokens, accessToken: "rotated" }));
    const { app, socket } = makeApp({ api: authApi({ refreshToken }) });
    await app.actions.loadProfile();
    socket.handlers?.onOpen?.();
    socket.handlers?.onClose?.(4001, "");
    await vi.advanceTimersByTimeAsync(499);
    expect(socket.connects).toBe(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(socket.connects).toBe(2);
    expect(refreshToken).toHaveBeenCalledExactlyOnceWith(testTokens.refreshToken);
    socket.handlers?.onOpen?.();
    expect(socket.send).toHaveBeenLastCalledWith(expect.objectContaining({
      case: "identify", value: expect.objectContaining({ token: "rotated" }),
    }));
    socket.handlers?.onClose?.(4003, "");
    await vi.advanceTimersByTimeAsync(1000);
    expect(socket.connects).toBe(2);
    expect(app.store.getState().session).toBe("anonymous");
  });

  it("sends heartbeat and renews the same connection before expiry", async () => {
    vi.useFakeTimers();
    const tab = sharedSession(ready()).tab();
    vi.setSystemTime(testTime);
    const refreshToken = vi.fn(async () => ({ ...testTokens, accessToken: "new", accessExpiresAt: Date.now() + 60_000 }));
    const { app, socket } = makeApp({ api: authApi({ refreshToken }), session: { ...tab, now: Date.now } });
    await app.actions.loadProfile();
    socket.handlers?.onOpen?.();
    socket.handlers?.onFrame(readyFrame());
    await vi.advanceTimersByTimeAsync(25_000);
    expect(socket.send).toHaveBeenLastCalledWith(expect.objectContaining({ case: "heartbeat" }));
    await vi.advanceTimersByTimeAsync(15_000);
    expect(socket.connects).toBe(1);
    expect(socket.send).toHaveBeenLastCalledWith(expect.objectContaining({
      case: "identify", value: expect.objectContaining({ token: "new" }),
    }));
    expect(app.store.getState().connection).toBe("open");
    socket.handlers?.onFrame(readyFrame());
    expect(app.store.getState().connection).toBe("ready");
  });
});
