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
});
