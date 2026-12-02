import { create } from "@bufbuild/protobuf";
import { MessageDeletedSchema, ServerEventSchema } from "@api/molotalk/v1/gateway_pb";
import { MessageSchema } from "@api/molotalk/v1/types_pb";
import { Code, ConnectError } from "@connectrpc/connect";
import { afterEach, describe, expect, it, vi } from "vitest";

import { createStore, type ChatMessage } from "../state/store";
import type { MessageFileApi } from "./avatarApi";
import { createMessageActions, validText } from "./messageActions";
import type { MessageApi, MessagePage } from "./ports";
import { deferred } from "./test/authFixtures";

function item(id: string, revision = 1): ChatMessage {
  return { id, chatId: "chat", authorId: "person", authorName: "Author", clientId: id,
    revision, text: id, deleted: false, createdAt: 10 };
}

function created(id: string, revision = 1, kind: "messageCreated" | "messageUpdated" = "messageCreated") {
  return create(ServerEventSchema, { eventId: id, event: {
    case: kind, value: create(MessageSchema, { id, chatId: "chat",
      authorId: "person", clientMessageId: id, text: id, revision }),
  } });
}

function deleted(id: string, revision: number) {
  return create(ServerEventSchema, { event: {
    case: "messageDeleted", value: create(MessageDeletedSchema, { chatId: "chat", messageId: id, revision }),
  } });
}

const stop: (() => void)[] = [];
function setup(overrides: Partial<MessageApi> = {}, files?: MessageFileApi) {
  const store = createStore();
  const api: MessageApi = {
    send: async () => item("sent"),
    edit: async () => { throw new Error("unexpected edit"); },
    remove: async () => { throw new Error("unexpected remove"); },
    read: async () => ({ messages: [] }),
    ...overrides,
  };
  const actions = createMessageActions(store, api, () => "stable-key", undefined, files && {
    api: files, now: () => 10, session: async () => ({ accessToken: "test", userId: "person" }),
  });
  stop.push(actions.close);
  return { actions, store };
}

afterEach(() => { for (const close of stop.splice(0)) close(); });

describe("message files", () => {
  const attachment = { id: "file", filename: "image.png", contentType: "image/png", sizeBytes: 16, hasThumbnail: true };

  it("retries the incomplete step and then sends a file-only command with a stable payload", async () => {
    const prepare = vi.fn<MessageFileApi["prepare"]>().mockResolvedValue({
      id: attachment.id, url: "https://file.example.test", expiresAt: 50, contentType: "image/png",
    });
    const put = vi.fn<MessageFileApi["put"]>().mockResolvedValue(undefined);
    const complete = vi.fn<MessageFileApi["complete"]>().mockRejectedValueOnce(new Error("network"))
      .mockResolvedValue(undefined);
    const send = vi.fn<MessageApi["send"]>().mockRejectedValueOnce(new Error("lost response"))
      .mockResolvedValue({ ...item("saved"), text: "", attachments: [attachment], attachmentsLinked: true });
    const { actions, store } = setup({ send }, {
      prepare, put, complete, thumbnail: async () => new Blob(), download: async () => new Blob(),
    });
    actions.open("chat");
    actions.addFiles("chat", [new File(["invalid format"], "file.exe"), new File(["sample"], "image.png")]);
    await vi.waitFor(() => expect(store.getState().drafts.chat.files?.[0].status).toBe("failed"));
    expect(store.getState().drafts.chat.fileError).toBe("format");
    await actions.send("chat");
    expect(send).not.toHaveBeenCalled();
    const key = store.getState().drafts.chat.files?.[0].key;
    await actions.retryFile("chat", key!);
    expect(prepare).toHaveBeenCalledTimes(1);
    expect(put).toHaveBeenCalledTimes(1);
    expect(complete).toHaveBeenCalledTimes(2);
    await actions.send("chat");
    expect(store.getState().drafts.chat.pending?.status).toBe("failed");
    await actions.send("chat");
    expect(send.mock.calls.map((call) => call.slice(0, 4))).toEqual([
      ["chat", "stable-key", "", [attachment.id]],
      ["chat", "stable-key", "", [attachment.id]],
    ]);
    expect(store.getState().history.items).toMatchObject([{ id: "saved", attachments: [attachment] }]);
  });

  it("merges later binding without replacing the edited text or resurrecting a deletion", async () => {
    const earlier = { ...item("message", 2), text: "edited", attachments: [attachment], attachmentsLinked: false };
    const confirmed = { ...earlier, revision: 1, text: "old", attachmentsLinked: true };
    const read = vi.fn<MessageApi["read"]>().mockResolvedValueOnce({ messages: [earlier] })
      .mockResolvedValue({ messages: [confirmed] });
    const { actions, store } = setup({ read });
    actions.open("chat");
    await vi.waitFor(() => expect(store.getState().history.status).toBe("ready"));
    await actions.refresh();
    expect(store.getState().history.items).toMatchObject([
      { revision: 2, text: "edited", attachmentsLinked: true },
    ]);
    actions.event(deleted("message", 3));
    await actions.refresh();
    expect(store.getState().history.items[0]).toMatchObject({ revision: 3, deleted: true, attachmentsLinked: false });
    expect(store.getState().history.items[0].attachments).toBeUndefined();
  });

  it("discards asynchronous upload completion from an old session", async () => {
    const pending = deferred<Awaited<ReturnType<MessageFileApi["prepare"]>>>();
    const prepare = vi.fn<MessageFileApi["prepare"]>().mockImplementation(() => pending.promise);
    const put = vi.fn<MessageFileApi["put"]>();
    const { actions, store } = setup({}, {
      prepare, put, complete: async () => undefined, thumbnail: async () => new Blob(), download: async () => new Blob(),
    });
    actions.open("chat");
    actions.addFiles("chat", [new File(["sample"], "image.png")]);
    await vi.waitFor(() => expect(prepare).toHaveBeenCalledOnce());
    actions.reset();
    actions.open("chat");
    actions.draft("chat", "new session");
    pending.resolve({ id: "old", url: "https://file.example.test", expiresAt: 50, contentType: "image/png" });
    await pending.promise;
    expect(put).not.toHaveBeenCalled();
    expect(store.getState().drafts.chat.text).toBe("new session");
    expect(store.getState().drafts.chat.files).toBeUndefined();
  });
});

describe("text history", () => {
  it("refreshes the author independently of message revisions, tombstones, receipts and drafts", async () => {
    const retained = { ...item("10", 2), text: "edited", receiptSummary: { recipients: 1, delivered: 1, read: 1 } };
    const replaced = { ...item("20", 2), text: undefined, deleted: true };
    const read = vi.fn<MessageApi["read"]>()
      .mockResolvedValueOnce({ messages: [retained, replaced] })
      .mockResolvedValueOnce({ messages: [
        { ...retained, authorName: "Renamed" },
        { ...item("20"), authorName: "Renamed" },
      ] });
    const { actions, store } = setup({ read });
    actions.open("chat");
    await vi.waitFor(() => expect(store.getState().history.status).toBe("ready"));
    actions.draft("chat", "draft to keep");
    await actions.refresh();
    expect(store.getState().history.items).toEqual([
      { ...retained, authorName: "Renamed" },
      { ...replaced, authorName: "Renamed" },
    ]);
    expect(store.getState().drafts.chat?.text).toBe("draft to keep");
    actions.event(created("10", 3, "messageUpdated"));
    expect(store.getState().history.items[0]).toMatchObject({ revision: 3, authorName: "Renamed" });
  });

  it("uses Unicode code points and rejects whitespace", () => {
    expect(validText("😺".repeat(4096))).toBe(true);
    expect(validText("😺".repeat(4097))).toBe(false);
    expect(validText(" \u2003\t")).toBe(false);
  });

  it("keeps the failed draft and retries the same command once", async () => {
    let fail!: (error: Error) => void;
    const first = new Promise<ChatMessage>((_, reject) => { fail = reject; });
    const send = vi.fn<MessageApi["send"]>().mockImplementationOnce(() => first)
      .mockResolvedValue({ ...item("saved"), text: "hello" });
    const { actions, store } = setup({ send });
    actions.open("chat");
    actions.draft("chat", "hello");
    const request = actions.send("chat");
    await actions.send("chat");
    expect(send).toHaveBeenCalledTimes(1);
    fail(new Error("network"));
    await request;
    expect(store.getState().drafts.chat).toEqual({ text: "hello", pending: { id: "stable-key", status: "failed" } });
    actions.event(created("saved"));
    await actions.send("chat");
    expect(send.mock.calls).toEqual([["chat", "stable-key", "hello"], ["chat", "stable-key", "hello"]]);
    expect(store.getState().drafts.chat).toEqual({ text: "" });
    expect(store.getState().history.items.map(({ id }) => id)).toEqual(["saved"]);
  });

  it("does not restore history or a draft from a send that finishes after access is lost", async () => {
    const sent = deferred<ChatMessage>();
    const { actions, store } = setup({ send: () => sent.promise });
    actions.open("chat");
    actions.draft("chat", "draft to discard");
    const pending = actions.send("chat");
    actions.discard("chat");
    sent.resolve(item("saved"));
    await pending;
    expect(store.getState().history).toMatchObject({ chatId: null, items: [] });
    expect(store.getState().drafts.chat).toBeUndefined();
  });

  it("re-reads a wider window and catches a late lower ID and events between pages", async () => {
    const between = deferred<MessagePage>();
    const read = vi.fn<MessageApi["read"]>()
      .mockResolvedValueOnce({ messages: [item("20"), item("40")], cursor: "older"})
      .mockResolvedValueOnce({ messages: [item("40"), item("50")], cursor: "latest" })
      .mockResolvedValueOnce({ messages: [item("20"), item("30")], cursor: "range" })
      .mockImplementationOnce(() => between.promise)
      .mockResolvedValueOnce({ messages: [item("40"), item("50")], cursor: "latest-2" })
      .mockResolvedValueOnce({ messages: [item("20"), item("30"), item("35", 2), item("40"), item("50")] });
    const { actions, store } = setup({ read });
    actions.open("chat");
    await vi.waitFor(() => expect(store.getState().history.status).toBe("ready"));
    const refresh = actions.refresh();
    await vi.waitFor(() => expect(read).toHaveBeenCalledTimes(4));
    actions.event(created("35", 2));
    actions.event(created("35", 1));
    between.resolve({ messages: [item("40"), item("50")] });
    await refresh;
    await vi.waitFor(() => expect(read).toHaveBeenCalledTimes(6));
    expect(read.mock.calls.map(([, q]) => q.kind)).toEqual(["latest", "latest", "range", "cursor", "latest", "range"]);
    expect(store.getState().history.items.map(({ id, revision }) => [id, revision])).toEqual(
      [["20", 1], ["30", 1], ["35", 2], ["40", 1], ["50", 1]],
    );
  });

  it("preloads older rows and applies the server tombstone over an older event", async () => {
    const historical = { ...item("02", 2), text: undefined, deleted: true };
    const read = vi.fn<MessageApi["read"]>()
      .mockResolvedValueOnce({ messages: [item("10")], cursor: "older" })
      .mockResolvedValueOnce({ messages: [item("01"), historical] });
    const { actions, store } = setup({ read });
    actions.open("chat");
    await vi.waitFor(() => expect(store.getState().history.hasEarlier).toBe(true));
    await actions.loadEarlier();
    actions.event(created("02", 1));
    expect(read.mock.calls[1][1]).toEqual({ kind: "before", to: "10" });
    expect(store.getState().history.items).toEqual([item("01"), historical, item("10")]);
    expect(store.getState().history.hasEarlier).toBe(false);
  });

  it("remembers deletion before a row arrives and suppresses stale history and events", async () => {
    const pending = deferred<MessagePage>();
    const read = vi.fn<MessageApi["read"]>().mockImplementationOnce(() => pending.promise)
      .mockResolvedValueOnce({ messages: [] })
      .mockResolvedValue({ messages: [item("gone", 2)] });
    const { actions, store } = setup({ read });
    actions.open("chat");
    actions.event(deleted("gone", 3));
    actions.event(created("gone", 2, "messageUpdated"));
    expect(store.getState().history.items[0]).toMatchObject({ id: "gone", revision: 3, deleted: true, text: undefined });
    pending.resolve({ messages: [item("gone", 2)] });
    await vi.waitFor(() => expect(store.getState().history.items).toEqual([]));
    await actions.refresh();
    expect(store.getState().history.items[0]).toMatchObject({ id: "gone", revision: 3, deleted: true, text: undefined });
  });

  it("applies mutation RPCs monotonically within the originating window", async () => {
    const pending = deferred<ChatMessage>();
    const edit = vi.fn<MessageApi["edit"]>().mockResolvedValueOnce({ ...item("row", 2), text: "edited" })
      .mockImplementationOnce(() => pending.promise);
    const remove = vi.fn<MessageApi["remove"]>().mockResolvedValue({ id: "row", revision: 3 });
    const { actions, store } = setup({ edit, remove, read: async () => ({ messages: [item("row")] }) });
    actions.open("chat");
    await vi.waitFor(() => expect(store.getState().history.status).toBe("ready"));
    expect(await actions.edit("chat", "row", 1, "edited")).toBe("saved");
    expect(store.getState().history.items[0]?.text).toBe("edited");
    const stale = actions.edit("chat", "row", 2, "stale");
    expect(await actions.remove("chat", "row")).toBe(true);
    actions.event(created("row", 2));
    expect(store.getState().history.items[0]).toMatchObject({ revision: 3, deleted: true, text: undefined });
    actions.open("chat");
    pending.resolve({ ...item("row", 2), text: "stale" });
    await stale;
    expect(store.getState().history.items[0]?.text).toBe("row");
  });

  it("clears protected data and ignores completion after route or session change", async () => {
    const old = deferred<MessagePage>();
    const read = vi.fn<MessageApi["read"]>().mockImplementationOnce(() => old.promise)
      .mockRejectedValue(new ConnectError("not a member", Code.NotFound));
    const { actions, store } = setup({ read });
    actions.open("chat");
    actions.draft("chat", "private");
    actions.open("other");
    old.resolve({ messages: [item("secret")] });
    await vi.waitFor(() => expect(store.getState().history.status).toBe("unavailable"));
    expect(read.mock.calls[0][2].aborted).toBe(true);
    expect(store.getState().history.items).toEqual([]);
    expect(store.getState().drafts.chat.text).toBe("private");
    actions.reset();
    expect(store.getState().drafts).toEqual({});
    expect(store.getState().history.chatId).toBeNull();
  });
});
