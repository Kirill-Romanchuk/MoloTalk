import type { ServerEvent } from "@api/molotalk/v1/gateway_pb";
import { Code, ConnectError } from "@connectrpc/connect";

import { emptyHistory, type ChatMessage, type MessageDraft, type Store } from "../state/store";
import { newClientId } from "./clientId";
import { messageFromWire } from "./messageApi";
import type { MessageApi, MessagePage, MessageQuery } from "./ports";

export function validText(text: string): boolean {
  return !/^\p{White_Space}*$/u.test(text) && validEditText(text);
}

export function validEditText(text: string): boolean {
  return !text.includes("\0") && [...text].length <= 4096;
}

function put(messages: Map<string, ChatMessage>, item: ChatMessage) {
  const previous = messages.get(item.id);
  if (!previous || item.revision > previous.revision ||
    (item.revision === previous.revision && item.deleted && !previous.deleted)) {
    messages.set(item.id, item);
  }
}

function merge(...sources: readonly ChatMessage[][]): ChatMessage[] {
  const messages = new Map<string, ChatMessage>();
  for (const source of sources) for (const item of source) put(messages, item);
  return [...messages.values()].sort((a, b) => a.id < b.id ? -1 : a.id > b.id ? 1 : 0);
}

interface Window {
  id: string;
  floor: string | null;
  loaded: boolean;
  deletions: Map<string, number>;
  authorNames: Map<string, string>;
  dispose?: () => void;
  request?: {
    controller: AbortController;
    edits: Map<string, ChatMessage>;
    again: boolean;
  };
}

function withAuthorName(window: Window, item: ChatMessage): ChatMessage {
  const authorName = window.authorNames.get(item.authorId);
  return authorName !== undefined && authorName !== item.authorName ? { ...item, authorName } : item;
}

function withDeletion(window: Window, item: ChatMessage): ChatMessage {
  const revision = window.deletions.get(item.id) ?? 0;
  if (item.deleted && item.revision > revision) window.deletions.set(item.id, item.revision);
  if (revision >= item.revision && (revision > item.revision || !item.deleted)) {
    return { ...item, revision, deleted: true, text: undefined };
  }
  return item;
}

const emptyDraft: MessageDraft = { text: "" };

function accessDenied(error: unknown) {
  const code = ConnectError.from(error).code;
  return code === Code.Unauthenticated || code === Code.PermissionDenied || code === Code.NotFound;
}

export function createMessageActions(
  store: Store, api: MessageApi, newId = newClientId, observe?: (items: ChatMessage[], summariesOnly?: boolean) => void,
) {
  let current: Window | undefined;
  let session = 0;

  function replaceDraft(id: string, draft: MessageDraft) {
    store.update((state) => ({ drafts: { ...state.drafts, [id]: draft } }));
  }

  function putInWindow(item: ChatMessage) {
    if (!current || current.id !== item.chatId) return;
    if (store.getState().history.status === "unavailable") return;
    item = withAuthorName(current, withDeletion(current, item));
    const request = current.request;
    if (request) {
      put(request.edits, item);
      request.again = true;
    }
    if (current.floor && item.id < current.floor) return;
    store.update((state) => ({ history: { ...state.history, items: merge(state.history.items, [item]) } }));
  }

  function deleteInWindow(window: Window, id: string, revision: number) {
    const original = store.getState().history.items.find((item) => item.id === id);
    if (revision <= (window.deletions.get(id) ?? 0) || (original && revision < original.revision)) return;
    window.deletions.set(id, revision);
    if (original) putInWindow({ ...original, deleted: true, text: undefined, revision });
    else void read();
  }

  async function allPages(window: Window, first: MessagePage, signal: AbortSignal) {
    const messages = [...first.messages];
    let cursor = first.cursor;
    while (cursor) {
      const page = await api.read(window.id, { kind: "cursor", cursor }, signal);
      messages.push(...page.messages);
      cursor = page.cursor;
    }
    return messages;
  }

  async function read(older = false): Promise<void> {
    const window = current;
    if (!window) return;
    if (window.request) {
      if (!older) window.request.again = true;
      return;
    }
    const floor = window.floor;
    if (older && !floor) return;
    const request = { controller: new AbortController(), edits: new Map<string, ChatMessage>(), again: false };
    window.request = request;
    const { signal } = request.controller;
    store.update((state) => ({
      history: { ...state.history, paging: older, status: window.loaded ? "ready" : "loading" },
    }));

    try {
      const query: MessageQuery = older && floor ? { kind: "before", to: floor } : { kind: "latest" };
      const first = await api.read(window.id, query, signal);
      let messages = first.messages;
      let nextFloor = first.cursor ? messages[0]?.id ?? floor : null;
      if (!older && window.loaded && first.cursor) {
        const latestFloor = messages[0]?.id;
        const latestEnd = messages.at(-1)?.id;
        if (floor && latestFloor && latestEnd) {
          const from = floor < latestFloor ? floor : latestFloor;
          if (from !== latestFloor) {
            const whole = await api.read(window.id, { kind: "range", from, to: latestEnd }, signal);
            messages = await allPages(window, whole, signal);
          }
          nextFloor = from;
        } else {
          messages = await allPages(window, first, signal);
          nextFloor = null;
        }
      }
      if (current !== window || signal.aborted) return;

      const previous = store.getState().history.items;
      const inRead = new Set(messages.map((item) => item.id));
      const existing = older ? previous : previous.filter((item) => inRead.has(item.id));
      const concurrent = [...request.edits.values()].filter((item) => nextFloor === null || item.id >= nextFloor);
      for (const { authorId, authorName } of messages) {
        if (authorName) window.authorNames.set(authorId, authorName);
      }
      const merged = merge(messages, existing, concurrent).map((item) => withAuthorName(window, withDeletion(window, item)));
      window.floor = nextFloor;
      window.loaded = true;
      observe?.(messages, true);
      observe?.(merged);
      store.update({ history: { chatId: window.id, items: merged, status: "ready", paging: false, hasEarlier: nextFloor !== null } });
    } catch (error) {
      if (current !== window || signal.aborted) return;
      if (accessDenied(error)) {
        window.loaded = false;
        window.floor = null;
        window.authorNames.clear();
        store.update({ history: { ...emptyHistory(window.id), status: "unavailable" } });
      } else {
        store.update((state) => ({ history: { ...state.history, status: "error", paging: false } }));
      }
      request.again = false;
    } finally {
      if (current === window) {
        window.request = undefined;
        if (request.again) void read();
      }
    }
  }

  function close() {
    current?.request?.controller.abort();
    current?.dispose?.();
    current = undefined;
    store.update({ history: emptyHistory() });
  }

  return {
    open(id: string) {
      close();
      const window: Window = { id, loaded: false, floor: null, deletions: new Map(), authorNames: new Map() };
      current = window;
      store.update({ history: emptyHistory(id) });
      const refreshVisible = () => {
        if (!document.hidden && current === window) void read();
      };
      const timer = setInterval(refreshVisible, 30_000);
      document.addEventListener("visibilitychange", refreshVisible);
      window.dispose = () => {
        clearInterval(timer);
        document.removeEventListener("visibilitychange", refreshVisible);
      };
      void read();
      return () => { if (current === window) close(); };
    },
    close,
    discard(chatId: string) {
      if (current?.id === chatId) close();
      store.update((state) => {
        const drafts = { ...state.drafts };
        const messages = { ...state.messages };
        delete drafts[chatId];
        delete messages[chatId];
        return { drafts, messages };
      });
    },
    refresh() { return read(); },
    loadEarlier() { return read(true); },
    reset() {
      session += 1;
      close();
      store.update({ drafts: {} });
    },
    event(frame: ServerEvent) {
      const window = current;
      if (!window) return;
      const event = frame.event;
      if (event.case === "messageCreated" || event.case === "messageUpdated") {
        putInWindow(messageFromWire(event.value));
      } else if (event.case === "messageDeleted" && window.id === event.value.chatId) {
        deleteInWindow(window, event.value.messageId, event.value.revision);
      } else if (event.case === "membershipChanged" && window.id === event.value.chatId) {
        void read();
      }
    },
    async edit(id: string, messageId: string, expectedRevision: number, text: string) {
      const window = current;
      if (!window || window.id !== id || !validEditText(text)) return "failed";
      try {
        const message = await api.edit(id, messageId, expectedRevision, text);
        if (current === window) {
          observe?.([message]);
          putInWindow(message);
        }
        return "saved";
      } catch (error) {
        const code = ConnectError.from(error).code;
        if (current === window && (code === Code.Aborted || code === Code.FailedPrecondition || accessDenied(error))) {
          await read();
        }
        return code === Code.Aborted ? "conflict" : "failed";
      }
    },
    async remove(id: string, messageId: string) {
      const window = current;
      if (!window || window.id !== id) return false;
      try {
        const removed = await api.remove(id, messageId);
        if (current === window) deleteInWindow(window, removed.id, removed.revision);
        return true;
      } catch (error) {
        if (current === window && accessDenied(error)) await read();
        return false;
      }
    },
    draft(id: string, text: string) {
      const before = store.getState().drafts[id] ?? emptyDraft;
      if (before.pending?.status !== "sending") {
        replaceDraft(id, { text, pending: before.text === text ? before.pending : undefined });
      }
    },
    async send(id: string) {
      const draft = store.getState().drafts[id] ?? emptyDraft;
      if (draft.pending?.status === "sending" || !validText(draft.text)) return;
      const version = session;
      const key = draft.pending?.id ?? newId();
      replaceDraft(id, { text: draft.text, pending: { id: key, status: "sending" } });
      const currentAttempt = () => session === version && store.getState().drafts[id]?.pending?.id === key;
      try {
        const message = await api.send(id, key, draft.text);
        if (!currentAttempt()) return;
        replaceDraft(id, emptyDraft);
        observe?.([message]);
        putInWindow(message);
      } catch {
        if (currentAttempt()) {
          replaceDraft(id, { text: draft.text, pending: { id: key, status: "failed" } });
        }
      }
    },
  };
}

export type MessageActions = ReturnType<typeof createMessageActions>;
