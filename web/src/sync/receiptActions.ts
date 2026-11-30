import type { ServerEvent } from "@api/molotalk/v1/gateway_pb";
import { Code, ConnectError } from "@connectrpc/connect";

import type { ChatMessage, ReceiptSummary, Store } from "../state/store";
import { messageFromWire, receiptSummaryFromWire } from "./messageApi";
import type { ReadState, ReceiptApi } from "./ports";

const batchSize = 100;
const retryLimit = 30_000;
type AckKind = "delivery" | "read";

interface Queue {
  running: boolean;
  retry: number;
  timer?: ReturnType<typeof setTimeout>;
}

function terminal(code: Code) {
  return code === Code.PermissionDenied || code === Code.InvalidArgument;
}

export function createReceiptActions(store: Store, api: ReceiptApi) {
  let session = new AbortController();
  const deliveries = new Map<string, Set<string>>();
  const delivered = new Set<string>();
  const read = new Set<string>();
  let visible: { chatId: string; ids: string[] } | undefined;
  const queues: Record<AckKind, Queue> = {
    delivery: { running: false, retry: 0 }, read: { running: false, retry: 0 },
  };
  let snapshotVersion = 0;
  let refreshing = false;
  let refreshAgain = false;

  function summary(messageId: string, next: ReceiptSummary) {
    const previous = store.getState().receiptSummaries[messageId];
    const merged = previous ? {
      recipients: Math.max(previous.recipients, next.recipients),
      delivered: Math.max(previous.delivered, next.delivered),
      read: Math.max(previous.read, next.read),
    } : next;
    if (previous && previous.recipients === merged.recipients &&
      previous.delivered === merged.delivered && previous.read === merged.read) return;
    store.update((state) => ({ receiptSummaries: { ...state.receiptSummaries, [messageId]: merged } }));
  }

  function applyStates(states: ReadState[], replace: boolean) {
    snapshotVersion += 1;
    const counts = Object.fromEntries(states.map((state) => [state.chatId, state.unreadCount]));
    store.update((state) => ({ unreadCounts: replace ? counts : { ...state.unreadCounts, ...counts } }));
  }

  async function refresh() {
    if (!store.getState().profile) return;
    if (refreshing) {
      refreshAgain = true;
      return;
    }
    const { signal } = session;
    const version = snapshotVersion;
    refreshing = true;
    try {
      const states = await api.getReadStates(signal);
      if (!signal.aborted && snapshotVersion === version && !refreshAgain) applyStates(states, true);
    } catch {
      // Keep the last successful snapshot until the next reconciliation.
    } finally {
      if (!signal.aborted) {
        refreshing = false;
        if (refreshAgain) {
          refreshAgain = false;
          void refresh();
        }
      }
    }
  }

  function removePending(chatId: string, id: string) {
    const pending = deliveries.get(chatId);
    pending?.delete(id);
    if (pending?.size === 0) deliveries.delete(chatId);
  }

  function forgetVisible(chatId: string, ids: string[]) {
    if (visible?.chatId === chatId) {
      const gone = new Set(ids);
      visible.ids = visible.ids.filter((id) => !gone.has(id));
    }
  }

  function removeDeleted(chatId: string, id: string) {
    removePending(chatId, id);
    forgetVisible(chatId, [id]);
  }

  function nextBatch(kind: AckKind) {
    if (kind === "read") {
      const { history } = store.getState();
      if (!visible || document.hidden || history.chatId !== visible.chatId || history.status === "unavailable") return;
      return { chatId: visible.chatId, ids: visible.ids.filter((id) => !read.has(id)).slice(0, batchSize) };
    }
    const first = deliveries.entries().next();
    if (!first.done) return { chatId: first.value[0], ids: [...first.value[1]].slice(0, batchSize) };
  }

  function schedule(kind: AckKind) {
    const queue = queues[kind];
    if (queue.running || queue.timer !== undefined || !nextBatch(kind)?.ids.length) return;
    const { signal } = session;
    queue.timer = setTimeout(() => {
      queue.timer = undefined;
      void flush(kind, signal);
    }, queue.retry);
  }

  async function flush(kind: AckKind, signal: AbortSignal) {
    const batch = nextBatch(kind);
    const profile = store.getState().profile;
    if (!batch?.ids.length || !profile || signal.aborted) return;
    const { chatId, ids } = batch;
    const queue = queues[kind];
    const version = snapshotVersion;
    queue.running = true;
    try {
      if (kind === "delivery") {
        await api.confirmDelivery(chatId, ids, signal);
      } else {
        const state = await api.markRead(chatId, ids, signal);
        if (!signal.aborted && version === snapshotVersion) applyStates([state], false);
        if (!signal.aborted) void refresh();
      }
      if (!signal.aborted) {
        for (const id of ids) {
          delivered.add(id);
          if (kind === "read") read.add(id);
          removePending(chatId, id);
        }
        queue.retry = 0;
      }
    } catch (error) {
      if (signal.aborted) return;
      const code = ConnectError.from(error).code;
      if (code === Code.NotFound) {
        // A later membership change can make the original receipts accessible again.
        if (kind === "read") forgetVisible(chatId, ids);
        else deliveries.delete(chatId);
        queue.retry = 0;
      } else if (terminal(code)) {
        for (const id of ids) {
          if (kind === "read") read.add(id);
          else {
            delivered.add(id);
            removePending(chatId, id);
          }
        }
        queue.retry = 0;
      } else {
        queue.retry = Math.min(retryLimit, queue.retry ? 2 * queue.retry : 500);
      }
    } finally {
      if (!signal.aborted) {
        queue.running = false;
        schedule(kind);
      }
    }
  }

  function observeSummary(item: ChatMessage) {
    if (!item.deleted && item.authorId === store.getState().profile?.id && item.receiptSummary) {
      summary(item.id, item.receiptSummary);
    }
  }

  function observe(items: ChatMessage[], summariesOnly = false) {
    const actor = store.getState().profile?.id;
    if (!actor) return;
    if (summariesOnly) {
      for (const item of items) observeSummary(item);
      return;
    }
    for (const item of items) {
      if (item.deleted) {
        removeDeleted(item.chatId, item.id);
      } else if (item.authorId === actor) {
        if (item.receiptSummary) summary(item.id, item.receiptSummary);
      } else if (!delivered.has(item.id)) {
        let pending = deliveries.get(item.chatId);
        if (!pending) {
          pending = new Set();
          deliveries.set(item.chatId, pending);
        }
        pending.add(item.id);
      }
    }
    schedule("delivery");
  }

  return {
    observe,
    observeSummary,
    setVisible(chatId: string, ids: string[]) {
      visible = { chatId, ids };
      schedule("read");
    },
    ready(states: ReadState[]) {
      applyStates(states, true);
    },
    refresh,
    event(frame: ServerEvent) {
      const event = frame.event;
      if (event.case === "receiptUpdated") {
        const { chatId, messageId, receiptSummary, receipt } = event.value;
        if (receiptSummary) summary(messageId, receiptSummaryFromWire(receiptSummary));
        if (receipt && receipt.userId === store.getState().profile?.id) {
          if (receipt.deliveredAt) {
            delivered.add(messageId);
            removePending(chatId, messageId);
          }
          if (receipt.readAt) read.add(messageId);
          void refresh();
        }
      } else if (event.case === "messageCreated" || event.case === "messageUpdated") {
        observe([messageFromWire(event.value)]);
        if (event.case === "messageCreated") void refresh();
      } else if (event.case === "messageDeleted") {
        removeDeleted(event.value.chatId, event.value.messageId);
        void refresh();
      } else if (event.case === "membershipChanged") {
        void refresh();
      }
    },
    reset() {
      session.abort();
      session = new AbortController();
      refreshing = false;
      refreshAgain = false;
      visible = undefined;
      for (const queue of Object.values(queues)) {
        clearTimeout(queue.timer);
        queue.timer = undefined;
        queue.running = false;
        queue.retry = 0;
      }
      deliveries.clear();
      delivered.clear();
      read.clear();
      store.update({ receiptSummaries: {}, unreadCounts: {} });
    },
  };
}

export type ReceiptActions = ReturnType<typeof createReceiptActions>;
