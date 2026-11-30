import { create } from "@bufbuild/protobuf";
import { HeartbeatSchema, IdentifySchema, type ServerEvent } from "@api/molotalk/v1/gateway_pb";

import type { SessionActions } from "./authSession";
import type { ClientFrame, GatewaySession, ReadState, ServerFrame, SocketPort } from "./ports";
import type { Store } from "../state/store";
import type { Message } from "@api/molotalk/v1/types_pb";

interface RealtimeActions {
  selectChat(chatId: string): void;
  startRealtime(): void;
  stopRealtime(): void;
}

export type AppActions = RealtimeActions & SessionActions & { observeProfile(): () => void };

export interface ActionDeps {
  store: Store;
  socket: SocketPort;
  now(): number;
  session(rejectedAccess?: string): Promise<GatewaySession | null>;
  revoke(id: string): Promise<void>;
  reconcile(history?: boolean): void;
  event?(event: ServerEvent): void;
  ready?(states: ReadState[]): void;
  observeMessage?(message: Message): void;
}

type Timeout = ReturnType<typeof setTimeout>;

interface Connection {
  session: GatewaySession;
  close?: () => void;
  ready: boolean;
  lastAck: number;
  heartbeat?: Timeout;
  readyDeadline?: Timeout;
  renew?: Timeout;
}

const heartbeatPeriod = 25_000;
const heartbeatTimeout = 60_000;
const readyTimeout = 10_000;
const maximumRememberedEvents = 512;

export function createActions({ store, socket, now, session, revoke, reconcile, event: onEvent, ready, observeMessage }: ActionDeps): RealtimeActions {
  let active = false;
  let generation = 0;
  let attempts = 0;
  let reconnect: Timeout | undefined;
  let current: Connection | null = null;
  const seen = new Map<string, true>();
  const revisions = new Map<string, number>();

  function remember<T>(map: Map<string, T>, id: string, value: T) {
    if (map.size >= maximumRememberedEvents && !map.has(id)) {
      const oldest = map.keys().next();
      if (!oldest.done) map.delete(oldest.value);
    }
    map.set(id, value);
  }

  function release() {
    if (!current) return;
    const previous = current;
    current = null;
    clearTimeout(previous.heartbeat);
    clearTimeout(previous.readyDeadline);
    clearTimeout(previous.renew);
    previous.close?.();
  }

  function retry(rejectedAccess?: string) {
    if (!active) return;
    const delay = Math.min(500 * 2 ** Math.min(attempts, 6), 30_000);
    attempts += 1;
    reconnect = setTimeout(() => void connect(rejectedAccess), delay);
  }

  function disconnected(connection: Connection, code: number) {
    if (current !== connection) return;
    release();
    store.update({ connection: "closed" });
    if (code === 4003) {
      active = false;
      void revoke(connection.session.id).catch(() => store.update({ error: "session_unavailable" }));
      return;
    }
    retry(code === 4001 ? connection.session.accessToken : undefined);
  }

  function send(connection: Connection, frame: ClientFrame) {
    try {
      socket.send?.(frame);
    } catch {
      disconnected(connection, 1006);
    }
  }

  function identify(connection: Connection) {
    connection.ready = false;
    store.update({ connection: "open" });
    clearTimeout(connection.readyDeadline);
    connection.readyDeadline = setTimeout(() => disconnected(connection, 1006), readyTimeout);
    send(connection, { case: "identify", value: create(IdentifySchema, { token: connection.session.accessToken }) });
  }

  function heartbeat(connection: Connection) {
    if (current !== connection) return;
    if (now() - connection.lastAck > heartbeatTimeout) {
      disconnected(connection, 4008);
      return;
    }
    connection.heartbeat = setTimeout(() => heartbeat(connection), heartbeatPeriod);
    send(connection, { case: "heartbeat", value: create(HeartbeatSchema) });
  }

  async function renew(connection: Connection) {
    try {
      const tokens = await session(connection.session.accessToken);
      if (current !== connection) return;
      if (!tokens || tokens.id !== connection.session.id) {
        disconnected(connection, 1006);
        return;
      }
      connection.session = tokens;
      identify(connection);
    } catch {
      disconnected(connection, 1006);
    }
  }

  function receive(connection: Connection, frame: ServerFrame) {
    if (frame.case === "ready") {
      if (frame.value.userId !== connection.session.userId) {
        disconnected(connection, 1002);
        return;
      }
      connection.ready = true;
      connection.lastAck = now();
      attempts = 0;
      clearTimeout(connection.readyDeadline);
      clearTimeout(connection.renew);
      const remaining = connection.session.expiresAt - now();
      const lead = Math.min(30_000, Math.max(1_000, remaining / 3));
      connection.renew = setTimeout(() => void renew(connection), Math.max(1_000, remaining - lead));
      store.update({ connection: "ready", ...(store.getState().error === "socket_error" ? { error: null } : {}) });
      ready?.(frame.value.readStates);
      reconcile(true);
      return;
    }
    if (frame.case === "heartbeatAck") {
      connection.lastAck = now();
      return;
    }
    if (!connection.ready || seen.has(frame.value.eventId)) return;
    remember(seen, frame.value.eventId, true);

    const event = frame.value.event;
    if (event.case === "messageCreated" || event.case === "messageUpdated") observeMessage?.(event.value);
    if (event.case === "messageCreated" || event.case === "messageUpdated" || event.case === "messageDeleted") {
      const id = event.case === "messageDeleted" ? event.value.messageId : event.value.id;
      if (event.value.revision <= (revisions.get(id) ?? 0)) return;
      remember(revisions, id, event.value.revision);
    }
    onEvent?.(frame.value);
    store.update({ lastEventType: event.case ?? null });
    if (event.case !== "profileChanged" && event.case !== "presenceChanged" && event.case !== "receiptUpdated") reconcile();
  }

  async function connect(rejectedAccess?: string) {
    const request = generation;
    store.update({ connection: "connecting" });
    try {
      const tokens = await session(rejectedAccess);
      if (!active || request !== generation) return;
      if (!tokens) {
        store.update({ connection: "closed" });
        return;
      }
      const connection: Connection = { session: tokens, ready: false, lastAck: now() };
      current = connection;
      const close = socket.connect({
        onOpen() {
          if (current !== connection) return;
          connection.heartbeat = setTimeout(() => heartbeat(connection), heartbeatPeriod);
          identify(connection);
        },
        onFrame(frame) {
          if (current === connection) receive(connection, frame);
        },
        onUnknown() {
          if (current === connection && connection.ready) reconcile(true);
        },
        onClose(code) {
          disconnected(connection, code);
        },
        onError() {
          if (current !== connection) return;
          store.update({ error: "socket_error" });
          disconnected(connection, 1006);
        },
      });
      if (current === connection) connection.close = close;
      else close();
    } catch {
      if (!active || request !== generation) return;
      release();
      store.update({ connection: "closed", error: "socket_error" });
      retry();
    }
  }

  return {
    selectChat(chatId) {
      store.update({ selectedChatId: chatId });
    },
    startRealtime() {
      if (active) return;
      active = true;
      void connect();
    },
    stopRealtime() {
      active = false;
      generation += 1;
      attempts = 0;
      clearTimeout(reconnect);
      release();
      seen.clear();
      revisions.clear();
      store.update({ connection: "closed" });
    },
  };
}
