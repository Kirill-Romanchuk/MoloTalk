import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { ReceiptUpdatedSchema, ServerEventSchema } from "@api/molotalk/v1/gateway_pb";
import { ReceiptSchema } from "@api/molotalk/v1/types_pb";
import { Code, ConnectError } from "@connectrpc/connect";
import { afterEach, expect, it, vi } from "vitest";

import { createStore, emptyHistory, type ChatMessage } from "../state/store";
import { createReceiptActions } from "./receiptActions";
import { createMessageActions } from "./messageActions";
import type { MessageApi, ReadState, ReceiptApi } from "./ports";
import { deferred, testProfile } from "./test/authFixtures";

function incoming(id: string, chatId = "chat"): ChatMessage {
  return { id, chatId, clientId: id, authorId: "peer", authorName: "Peer", revision: 1, deleted: false, createdAt: 0 };
}

function setup(overrides: Partial<ReceiptApi> = {}) {
  const store = createStore({ profile: testProfile, history: { ...emptyHistory("chat"), status: "ready" } });
  const api = {
    confirmDelivery: vi.fn<ReceiptApi["confirmDelivery"]>(async () => {}),
    markRead: vi.fn<ReceiptApi["markRead"]>(async (chatId) => ({ chatId, unreadCount: 0 })),
    getReadStates: vi.fn<ReceiptApi["getReadStates"]>(async () => [{ chatId: "chat", unreadCount: 0 }]),
  };
  return { store, api, actions: createReceiptActions(store, { ...api, ...overrides }) };
}

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

it("acknowledges background delivery, then reads only visible IDs in the open chat", async () => {
  vi.useFakeTimers();
  const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(true);
  const { actions, api, store } = setup();
  actions.observe([incoming("early"), incoming("later"), incoming("later"), incoming("extra", "other"),
    { ...incoming("own"), authorId: testProfile.id }, { ...incoming("deleted"), deleted: true }]);
  actions.setVisible("chat", ["later"]);
  await vi.advanceTimersByTimeAsync(1);
  expect(api.confirmDelivery.mock.calls.map(([chatId, ids]) => [chatId, ids])).toEqual([
    ["chat", ["early", "later"]], ["other", ["extra"]],
  ]);
  expect(api.markRead).not.toHaveBeenCalled();

  hidden.mockReturnValue(false);
  actions.setVisible("other", ["extra"]);
  await vi.advanceTimersByTimeAsync(1);
  expect(api.markRead).not.toHaveBeenCalled();
  actions.setVisible("chat", ["later"]);
  await vi.advanceTimersByTimeAsync(1);
  expect(api.markRead.mock.calls.map(([chatId, ids]) => [chatId, ids])).toEqual([["chat", ["later"]]]);
  expect(store.getState().unreadCounts.chat).toBe(0);
  actions.reset();
});

it("batches deliveries and safely retries after a lost RPC answer", async () => {
  vi.useFakeTimers();
  const delivery = vi.fn<ReceiptApi["confirmDelivery"]>().mockRejectedValueOnce(new ConnectError("lost", Code.Unavailable))
    .mockResolvedValue(undefined);
  const { actions } = setup({ confirmDelivery: delivery });
  const items = Array.from({ length: 101 }, (_, index) => incoming(String(index)));
  actions.observe(items);
  await vi.advanceTimersByTimeAsync(2);
  expect(delivery).toHaveBeenCalledTimes(1);
  await vi.advanceTimersByTimeAsync(501);
  expect(delivery.mock.calls.map(([, ids]) => ids.length)).toEqual([100, 100, 1]);
  expect(delivery.mock.calls[0][1]).toEqual(delivery.mock.calls[1][1]);
  actions.reset();
});

it("retries read only when the exact row is visible again", async () => {
  vi.useFakeTimers();
  const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(false);
  const mark = vi.fn<ReceiptApi["markRead"]>().mockRejectedValueOnce(new ConnectError("lost", Code.Unavailable))
    .mockResolvedValue({ chatId: "chat", unreadCount: 1 });
  const { actions } = setup({ markRead: mark });
  actions.setVisible("chat", ["later"]);
  await vi.advanceTimersByTimeAsync(1);
  hidden.mockReturnValue(true);
  await vi.advanceTimersByTimeAsync(500);
  expect(mark).toHaveBeenCalledTimes(1);
  hidden.mockReturnValue(false);
  actions.setVisible("chat", ["later"]);
  await vi.advanceTimersByTimeAsync(501);
  expect(mark.mock.calls.map(([, ids]) => ids)).toEqual([["later"], ["later"]]);
  actions.reset();
});

it("ignores an old unread response, coalesces reconciliation and clears the previous account", async () => {
  const pending = deferred<ReadState[]>();
  const prior = deferred<ReadState[]>();
  const load = vi.fn<ReceiptApi["getReadStates"]>()
    .mockImplementationOnce(() => pending.promise)
    .mockResolvedValueOnce([{ chatId: "chat", unreadCount: 1 }])
    .mockImplementationOnce(() => prior.promise);
  const { actions, store } = setup({ getReadStates: load });
  actions.ready([{ chatId: "chat", unreadCount: 5 }]);
  const first = actions.refresh();
  actions.ready([{ chatId: "chat", unreadCount: 2 }]);
  await actions.refresh();
  expect(store.getState().unreadCounts.chat).toBe(2);
  pending.resolve([{ chatId: "chat", unreadCount: 8 }]);
  await first;
  await vi.waitFor(() => expect(store.getState().unreadCounts.chat).toBe(1));
  const old = actions.refresh();
  actions.reset();
  prior.resolve([{ chatId: "chat", unreadCount: 99 }]);
  await old;
  expect(load.mock.calls[2][0].aborted).toBe(true);
  expect(store.getState().unreadCounts).toEqual({});
});

it("shares the recipient's ACK across tabs and keeps receipt progress independent of text revision", async () => {
  vi.useFakeTimers();
  const { actions, api, store } = setup();
  const own = { ...incoming("own"), authorId: testProfile.id };
  actions.observe([{ ...own, revision: 5, receiptSummary: { recipients: 2, delivered: 2, read: 0 } }]);
  actions.observeSummary({ ...own, revision: 2, receiptSummary: { recipients: 2, delivered: 2, read: 2 } });
  actions.observe([{ ...own, revision: 7, receiptSummary: { recipients: 2, delivered: 1, read: 0 } }]);
  expect(store.getState().receiptSummaries.own).toEqual({ recipients: 2, delivered: 2, read: 2 });

  const receipt = create(ReceiptSchema, { messageId: "incoming", userId: testProfile.id,
    deliveredAt: timestampFromMs(1), readAt: timestampFromMs(2) });
  actions.event(create(ServerEventSchema, { event: { case: "receiptUpdated",
    value: create(ReceiptUpdatedSchema, { chatId: "chat", messageId: receipt.messageId, receipt }),
  } }));
  actions.observe([incoming(receipt.messageId)]);
  actions.setVisible("chat", [receipt.messageId]);
  await vi.advanceTimersByTimeAsync(1);
  expect(api.confirmDelivery).not.toHaveBeenCalled();
  expect(api.markRead).not.toHaveBeenCalled();
  expect(api.getReadStates).toHaveBeenCalledTimes(1);
  actions.reset();
});

it("reads a newer summary even when the API page carries older text", async () => {
  const { actions, store } = setup();
  const own = { ...incoming("own"), authorId: testProfile.id, revision: 5, text: "current" };
  const read = vi.fn<MessageApi["read"]>().mockResolvedValueOnce({ messages: [own] })
    .mockResolvedValueOnce({ messages: [{ ...own, revision: 2, text: "old",
      receiptSummary: { recipients: 1, delivered: 1, read: 1 } }] });
  const messages = createMessageActions(store, {
    read,
    send: async () => own,
    edit: async () => own,
    remove: async () => ({ id: own.id, revision: 6 }),
  }, undefined, actions.observe);
  const close = messages.open("chat");
  await vi.waitFor(() => expect(store.getState().history.status).toBe("ready"));
  await messages.refresh();
  expect(store.getState().history.items[0]).toMatchObject({ revision: 5, text: "current" });
  expect(store.getState().receiptSummaries.own).toEqual({ recipients: 1, delivered: 1, read: 1 });
  close();
  actions.reset();
});
