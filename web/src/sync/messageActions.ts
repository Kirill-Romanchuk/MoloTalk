import type { ServerEvent } from "@api/molotalk/v1/gateway_pb";
import { Code, ConnectError } from "@connectrpc/connect";

import { emptyHistory, type ChatMessage, type DraftFile, type MessageDraft, type Store } from "../state/store";
import { MAX_MESSAGE_FILE_BYTES, messageFileContentType, type MessageFileApi, type UploadTicket } from "./avatarApi";
import { newClientId } from "./clientId";
import { messageFromWire } from "./messageApi";
import type { DialogSession, MessageApi, MessagePage, MessageQuery } from "./ports";

export function validText(text: string): boolean {
  return !/^\p{White_Space}*$/u.test(text) && validEditText(text);
}

export function validEditText(text: string): boolean {
  return !text.includes("\0") && [...text].length <= 4096;
}

export function canSendDraft(draft: MessageDraft): boolean {
  const files = draft.files ?? [];
  return validEditText(draft.text) && files.every((file) => file.status === "ready") &&
    (files.length > 0 || validText(draft.text));
}

function put(messages: Map<string, ChatMessage>, item: ChatMessage) {
  const previous = messages.get(item.id);
  const next = !previous || item.revision > previous.revision ||
    (item.revision === previous.revision && item.deleted && !previous.deleted) ? item : previous;
  if (next.deleted || !next.attachments?.length || next.attachmentsLinked) {
    messages.set(item.id, next);
    return;
  }
  const confirmation = next === item ? previous : item;
  messages.set(item.id, confirmation?.attachmentsLinked && confirmation.attachments?.length
    ? { ...next, attachmentsLinked: true } : next);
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
  authors: Map<string, Pick<ChatMessage, "authorName" | "authorAvatarId">>;
  dispose?: () => void;
  scope: AbortController;
  request?: {
    controller: AbortController;
    edits: Map<string, ChatMessage>;
    again: boolean;
  };
}

function withAuthor(window: Window, item: ChatMessage): ChatMessage {
  const author = window.authors.get(item.authorId);
  return author ? { ...item, ...author } : item;
}

function withDeletion(window: Window, item: ChatMessage): ChatMessage {
  const revision = window.deletions.get(item.id) ?? 0;
  if (item.deleted && item.revision > revision) window.deletions.set(item.id, item.revision);
  if (revision >= item.revision && (revision > item.revision || !item.deleted)) {
    return { ...item, revision, deleted: true, text: undefined, attachments: undefined, attachmentsLinked: false };
  }
  return item;
}

const emptyDraft: MessageDraft = { text: "" };

interface FileAccess {
  api: MessageFileApi;
  session(): Promise<DialogSession | null>;
  now(): number;
}

interface Upload {
  chatId: string;
  file: File;
  ticket?: UploadTicket;
  putDone?: boolean;
  controller?: AbortController;
}

function accessDenied(error: unknown) {
  const code = ConnectError.from(error).code;
  return code === Code.Unauthenticated || code === Code.PermissionDenied || code === Code.NotFound;
}

export function createMessageActions(
  store: Store, api: MessageApi, newId = newClientId, observe?: (items: ChatMessage[], summariesOnly?: boolean) => void,
  fileAccess?: FileAccess,
) {
  let current: Window | undefined;
  let session = 0;
  let fileKey = 0;
  const uploads = new Map<string, Upload>();

  function replaceDraft(id: string, draft: MessageDraft) {
    store.update((state) => ({ drafts: { ...state.drafts, [id]: draft } }));
  }

  function updateFile(id: string, file: DraftFile, fileError?: MessageDraft["fileError"]) {
    const draft = store.getState().drafts[id];
    if (!draft?.files?.some(({ key }) => key === file.key)) return;
    replaceDraft(id, { ...draft, files: draft.files.map((entry) => entry.key === file.key ? file : entry),
      fileError: fileError ?? draft.fileError });
  }

  async function uploadFile(key: string) {
    const upload = uploads.get(key);
    const window = current;
    if (!upload || !fileAccess || !window || window.id !== upload.chatId || upload.controller) return;
    const controller = new AbortController();
    upload.controller = controller;
    const { file, chatId } = upload;
    const active = () => current === window && uploads.get(key) === upload && !controller.signal.aborted;
    const signal = AbortSignal.any([controller.signal, window.scope.signal]);
    updateFile(chatId, { key, name: file.name, status: "uploading" });
    try {
      const currentSession = await fileAccess.session();
      if (!currentSession || !active()) throw new ConnectError("session required", Code.Unauthenticated);
      if (!upload.ticket || upload.ticket.expiresAt <= fileAccess.now()) {
        const ticket = await fileAccess.api.prepare(currentSession.accessToken, file, signal);
        if (!active()) return;
        upload.ticket = ticket;
        upload.putDone = false;
      }
      if (!active()) return;
      if (!upload.putDone) {
        await fileAccess.api.put(upload.ticket, file, signal);
        if (!active()) return;
        upload.putDone = true;
      }
      await fileAccess.api.complete(currentSession.accessToken, upload.ticket.id, signal);
      if (!active()) return;
      updateFile(chatId, { key, name: file.name, status: "ready", attachmentId: upload.ticket.id });
      uploads.delete(key);
    } catch (error) {
      if (!active()) return;
      const invalid = ConnectError.from(error).code === Code.InvalidArgument;
      if (invalid) {
        upload.ticket = undefined;
        upload.putDone = false;
      }
      updateFile(chatId, { key, name: file.name, status: "failed" }, invalid ? "format" : undefined);
    } finally {
      if (upload.controller === controller) upload.controller = undefined;
    }
  }

  function putInWindow(item: ChatMessage) {
    if (!current || current.id !== item.chatId) return;
    if (store.getState().history.status === "unavailable") return;
    item = withAuthor(current, withDeletion(current, item));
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
    if (original) putInWindow({
      ...original, deleted: true, text: undefined, attachments: undefined, attachmentsLinked: false, revision,
    });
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
      for (const { authorId, authorName, authorAvatarId } of messages) {
        if (authorName) window.authors.set(authorId, { authorName, authorAvatarId });
      }
      const merged = merge(messages, existing, concurrent).map((item) => withAuthor(window, withDeletion(window, item)));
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
        window.authors.clear();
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
    const window = current;
    current = undefined;
    window?.request?.controller.abort();
    window?.scope.abort();
    window?.dispose?.();
    if (window) {
      for (const [key, upload] of uploads) {
        if (upload.chatId !== window.id || !upload.controller) continue;
        upload.controller.abort();
        upload.controller = undefined;
        updateFile(window.id, { key, name: upload.file.name, status: "failed" });
      }
    }
    store.update({ history: emptyHistory() });
  }

  return {
    open(id: string) {
      close();
      const window: Window = {
        id, loaded: false, floor: null, deletions: new Map(), authors: new Map(), scope: new AbortController(),
      };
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
      for (const [key, upload] of uploads) {
        if (upload.chatId === chatId) uploads.delete(key);
      }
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
      uploads.clear();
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
        replaceDraft(id, { ...before, text, pending: before.text === text ? before.pending : undefined });
      }
    },
    addFiles(id: string, chosen: File[]) {
      if (!fileAccess || current?.id !== id) return;
      const draft = store.getState().drafts[id] ?? emptyDraft;
      if (draft.pending?.status === "sending") return;
      const files = [...draft.files ?? []];
      let fileError: MessageDraft["fileError"];
      const added: string[] = [];
      for (const file of chosen) {
        if (files.length >= 5) { fileError = "count"; break; }
        if (!messageFileContentType(file.name)) { fileError = "format"; continue; }
        if (file.size === 0 || file.size > MAX_MESSAGE_FILE_BYTES) { fileError = "size"; continue; }
        const key = String(++fileKey);
        files.push({ key, name: file.name, status: "uploading" });
        uploads.set(key, { chatId: id, file });
        added.push(key);
      }
      replaceDraft(id, { ...draft, files, fileError, pending: added.length ? undefined : draft.pending });
      for (const key of added) void uploadFile(key);
    },
    removeFile(id: string, key: string) {
      const draft = store.getState().drafts[id];
      if (current?.id !== id || !draft?.files || draft.pending?.status === "sending") return;
      uploads.get(key)?.controller?.abort();
      uploads.delete(key);
      replaceDraft(id, { ...draft, files: draft.files.filter((file) => file.key !== key),
        pending: undefined, fileError: undefined });
    },
    retryFile(id: string, key: string) {
      if (uploads.get(key)?.chatId === id) return uploadFile(key);
    },
    async loadFile(chatId: string, messageId: string, id: string, thumbnail: boolean, signal: AbortSignal) {
      const window = current;
      const allowed = () => {
        if (!window || window !== current || window.id !== chatId || signal.aborted) return false;
        const item = store.getState().history.items.find((message) => message.id === messageId);
        return Boolean(!item?.deleted && item?.attachmentsLinked && item.attachments?.some((file) => file.id === id));
      };
      if (!window || !fileAccess || !allowed()) throw new ConnectError("attachment unavailable", Code.NotFound);
      const user = await fileAccess.session();
      if (!user || !allowed()) throw new ConnectError("attachment unavailable", Code.NotFound);
      const request = AbortSignal.any([signal, window.scope.signal]);
      const content = await (thumbnail
        ? fileAccess.api.thumbnail(user.accessToken, id, request)
        : fileAccess.api.download(user.accessToken, id, request));
      if (!allowed()) throw new ConnectError("attachment unavailable", Code.NotFound);
      return content;
    },
    async send(id: string) {
      const draft = store.getState().drafts[id] ?? emptyDraft;
      if (draft.pending?.status === "sending" || !canSendDraft(draft)) return;
      const version = session;
      const key = draft.pending?.id ?? newId();
      const ids = draft.files?.flatMap((file) => file.attachmentId ? [file.attachmentId] : []) ?? [];
      const window = current;
      if (ids.length > 0 && window?.id !== id) return;
      replaceDraft(id, { ...draft, pending: { id: key, status: "sending" } });
      const currentAttempt = () => session === version && store.getState().drafts[id]?.pending?.id === key;
      try {
        const message = await (ids.length > 0
          ? api.send(id, key, draft.text, ids, window?.scope.signal)
          : api.send(id, key, draft.text));
        if (!currentAttempt()) return;
        if (ids.length > 0 && current !== window) {
          replaceDraft(id, { ...draft, pending: { id: key, status: "failed" } });
          return;
        }
        replaceDraft(id, emptyDraft);
        observe?.([message]);
        putInWindow(message);
      } catch {
        if (currentAttempt()) {
          replaceDraft(id, { ...draft, pending: { id: key, status: "failed" } });
        }
      }
    },
  };
}

export type MessageActions = ReturnType<typeof createMessageActions>;
