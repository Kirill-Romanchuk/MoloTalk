import { Code, ConnectError } from "@connectrpc/connect";
import { describe, expect, it, vi } from "vitest";

import { createStore, type ChatSummary, type Profile } from "../state/store";
import { createDialogActions } from "./dialogActions";
import type { DialogApi, DialogPage } from "./ports";

const chat: ChatSummary = { id: "dialog", title: "Bob", kind: "direct" };
const peer: Profile = { id: "bob", displayName: "Bob" };

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((done) => { resolve = done; });
  return { promise, resolve };
}

function api(overrides: Partial<DialogApi> = {}): DialogApi {
  return {
    listChats: async () => ({ chats: [] }),
    getChat: async () => chat,
    searchUsers: async () => [],
    createDirectChat: async () => chat,
    ...overrides,
  };
}

describe("dialog actions", () => {
  it("reconciles all loaded pages and the card while retaining pagination and selection", async () => {
    const older: ChatSummary = { ...chat, id: "older", title: "Older" };
    const renamed = { ...older, title: "Renamed" };
    const pages = vi.fn<DialogApi["listChats"]>()
      .mockResolvedValueOnce({ chats: [chat], nextCursor: "first" })
      .mockResolvedValueOnce({ chats: [older], nextCursor: "second" })
      .mockResolvedValueOnce({ chats: [chat], nextCursor: "fresh-first" })
      .mockResolvedValueOnce({ chats: [renamed], nextCursor: "fresh-second" });
    const getChat = vi.fn<DialogApi["getChat"]>().mockResolvedValueOnce(older).mockResolvedValueOnce(renamed);
    const store = createStore();
    const actions = createDialogActions(store, api({ listChats: pages, getChat }));
    const unobserve = actions.observeDialogs();
    await actions.loadDialogs();
    await actions.loadDialogs(true);
    await actions.loadDialog(older.id);
    await actions.refreshDialogs();
    expect(pages.mock.calls).toEqual([[undefined], ["first"], [undefined], ["fresh-first"]]);
    expect(store.getState()).toMatchObject({
      chats: [chat, renamed], selectedChatId: older.id, dialogCard: { status: "ready", chat: renamed },
      dialogList: { status: "ready", cursor: "fresh-second" },
    });
    unobserve();
  });

  it("drops stale background searches and rejects a card that lost access", async () => {
    const later = deferred<Profile[]>();
    const lateList = deferred<DialogPage>();
    const pages = vi.fn<DialogApi["listChats"]>().mockResolvedValueOnce({ chats: [chat] }).mockReturnValueOnce(lateList.promise);
    const searchUsers = vi.fn<DialogApi["searchUsers"]>().mockResolvedValueOnce([peer]).mockReturnValueOnce(later.promise)
      .mockResolvedValueOnce([{ id: peer.id, displayName: "Robert" }]);
    const getChat = vi.fn<DialogApi["getChat"]>().mockResolvedValueOnce(chat)
      .mockRejectedValueOnce(new ConnectError("restricted", Code.PermissionDenied));
    const store = createStore();
    const actions = createDialogActions(store, api({ listChats: pages, searchUsers, getChat }));
    const unobserve = actions.observeDialogs();
    await actions.loadDialogs();
    await actions.loadDialog(chat.id);
    await actions.searchDialogUsers("Bob");
    const refreshing = actions.refreshDialogs();
    await actions.searchDialogUsers("Robert");
    expect(store.getState().chats).toEqual([]);
    lateList.resolve({ chats: [chat] });
    later.resolve([peer]);
    await refreshing;
    expect(store.getState()).toMatchObject({
      chats: [], dialogCard: { status: "not_found", chat: null },
      dialogSearch: { status: "ready", query: "Robert", users: [{ ...peer, displayName: "Robert" }] },
    });
    unobserve();
  });

  it("keeps newer search results when the old request finishes later", async () => {
    const old = deferred<Profile[]>();
    const current = deferred<Profile[]>();
    const searchUsers = vi.fn().mockReturnValueOnce(old.promise).mockReturnValueOnce(current.promise);
    const store = createStore();
    const actions = createDialogActions(store, api({ searchUsers }));

    const first = actions.searchDialogUsers("Al");
    const second = actions.searchDialogUsers("Bo");
    current.resolve([peer]);
    await second;
    old.resolve([{ id: "alice", displayName: "Alice" }]);
    await first;

    expect(store.getState().dialogSearch).toEqual({ status: "ready", query: "Bo", users: [peer] });
  });

  it("drops requests that finish after a session changes", async () => {
    const page = deferred<DialogPage>();
    const opened = deferred<ChatSummary>();
    const created = deferred<ChatSummary>();
    const store = createStore();
    const actions = createDialogActions(store, api({
      listChats: () => page.promise,
      getChat: () => opened.promise,
      createDirectChat: () => created.promise,
    }));

    const first = actions.loadDialogs();
    const second = actions.loadDialog(chat.id);
    const third = actions.openDirectChat(peer.id);
    actions.resetDialogs();
    page.resolve({ chats: [chat] });
    opened.resolve(chat);
    created.resolve(chat);
    await Promise.all([first, second]);
    await expect(third).resolves.toBeNull();

    expect(store.getState().chats).toEqual([]);
    expect(store.getState().dialogCard.chat).toBeNull();
    expect(store.getState().selectedChatId).toBeNull();
  });

  it("suspends the card, drops an older response and removes a group after access is revoked", async () => {
    const group: ChatSummary = { id: "group", title: "Test group", kind: "group", members: [] };
    const old = deferred<ChatSummary>();
    const getChat = vi.fn<DialogApi["getChat"]>().mockResolvedValueOnce(group).mockReturnValueOnce(old.promise)
      .mockRejectedValueOnce(new ConnectError("restricted", Code.NotFound));
    const listChats = vi.fn<DialogApi["listChats"]>().mockResolvedValueOnce({ chats: [group] })
      .mockResolvedValue({ chats: [] });
    const discard = vi.fn();
    const store = createStore();
    const actions = createDialogActions(store, api({ listChats, getChat }), undefined, discard);
    const unobserve = actions.observeDialogs();
    await actions.loadDialogs();
    await actions.loadDialog(group.id);
    const pending = actions.loadDialog(group.id);
    actions.suspendMembership(group.id);
    expect(store.getState().dialogCard).toEqual({ status: "loading", chat: null });
    await actions.refreshDialogs();
    old.resolve(group);
    await pending;
    expect(store.getState()).toMatchObject({ chats: [], dialogCard: { status: "not_found", chat: null } });
    expect(discard).toHaveBeenCalledExactlyOnceWith(group.id);
    unobserve();
  });
});
