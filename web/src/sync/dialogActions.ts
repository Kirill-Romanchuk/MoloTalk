import { Code, ConnectError } from "@connectrpc/connect";

import type { ChatSummary, DialogRequestStatus, Store } from "../state/store";
import type { DialogApi, GroupApi, GroupCommand } from "./ports";

export function createDialogActions(store: Store, api: DialogApi, groups?: GroupApi, onAccessLost?: (chatId: string) => void) {
  let session = 0;
  let listRequest = 0;
  let cardRequest = 0;
  let searchRequest = 0;
  let observedLists = 0;
  let depth = 1;
  let activeChatId: string | null = null;
  const deniedInList = new Set<string>();
  let pendingList: Promise<void> | undefined;
  let pendingCard: Promise<void> | undefined;
  let pendingSearch: Promise<void> | undefined;

  function removeChat(chatId: string) {
    deniedInList.add(chatId);
    onAccessLost?.(chatId);
    store.update((state) => ({
      chats: state.chats.filter(({ id }) => id !== chatId),
      ...(activeChatId === chatId ? { dialogCard: { status: "not_found" as const, chat: null } } : {}),
    }));
  }

  function clearDialogs(status: "idle" | "unauthenticated") {
    session += 1;
    listRequest += 1;
    cardRequest += 1;
    searchRequest += 1;
    depth = 1;
    activeChatId = null;
    deniedInList.clear();
    pendingList = pendingCard = pendingSearch = undefined;
    store.update((state) => ({
      chats: [], selectedChatId: null, messages: {},
      dialogVersion: state.dialogVersion + (status === "idle" ? 1 : 0),
      dialogList: { status }, dialogCard: { status, chat: null },
      dialogSearch: { status, query: "", users: [] }, directChatStatus: status,
    }));
  }

  function errorStatus(error: unknown): DialogRequestStatus {
    const code = ConnectError.from(error).code;
    if (code === Code.Unauthenticated) {
      clearDialogs("unauthenticated");
      return "unauthenticated";
    }
    return code === Code.NotFound ? "not_found" : "error";
  }

  async function readDialogs(more: boolean, background: boolean): Promise<void> {
    const current = store.getState().dialogList;
    const cursor = more ? current.cursor : undefined;
    if (more && (!cursor || current.status === "loading")) {
      return;
    }

    const request = ++listRequest;
    deniedInList.clear();
    if (!background) store.update({ dialogList: { status: "loading", cursor } });
    try {
      const chats = new Map<string, ChatSummary>();
      const pages = background ? depth : 1;
      let nextCursor = cursor;
      let read = 0;
      do {
        const page = await api.listChats(nextCursor);
        if (request !== listRequest) return;
        for (const chat of page.chats) chats.set(chat.id, chat);
        // A non-advancing cursor cannot usefully extend the snapshot.
        nextCursor = page.nextCursor === nextCursor ? undefined : page.nextCursor;
        read += 1;
      } while (read < pages && nextCursor);

      depth = more ? depth + 1 : read;
      store.update((state) => {
        const combined = more ? new Map(state.chats.map((chat) => [chat.id, chat])) : chats;
        if (more) for (const [id, chat] of chats) combined.set(id, chat);
        for (const id of deniedInList) combined.delete(id);
        return { chats: [...combined.values()], dialogList: { status: "ready", cursor: nextCursor } };
      });
    } catch (error) {
      if (request !== listRequest) return;
      const code = ConnectError.from(error).code;
      if (background && code !== Code.Unauthenticated && code !== Code.PermissionDenied) return;
      if (code === Code.PermissionDenied) {
        clearDialogs("idle");
        store.update({ dialogList: { status: "error" } });
        return;
      }
      const status = errorStatus(error);
      store.update({ dialogList: {
        status: status === "not_found" ? "error" : status,
        cursor: status === "unauthenticated" ? undefined : cursor,
      } });
    }
  }

  async function loadDialogs(more = false) {
    const request = readDialogs(more, false);
    pendingList = request;
    await request;
    if (pendingList === request) pendingList = undefined;
  }

  async function readDialog(chatId: string, background: boolean) {
    const request = ++cardRequest;
    if (!background) {
      store.update(({ dialogCard }) => ({
        selectedChatId: chatId,
        dialogCard: { status: "loading", chat: dialogCard.chat?.id === chatId ? dialogCard.chat : null },
      }));
    }
    try {
      const chat = await api.getChat(chatId);
      if (request === cardRequest) {
        deniedInList.delete(chatId);
        store.update({ dialogCard: { status: "ready", chat } });
      }
    } catch (error) {
      if (request !== cardRequest) return;
      const code = ConnectError.from(error).code;
      if (background && code !== Code.Unauthenticated && code !== Code.NotFound && code !== Code.PermissionDenied) return;
      const status = code === Code.PermissionDenied ? "not_found" : errorStatus(error);
      if (status === "not_found") removeChat(chatId);
      else store.update({ dialogCard: { status, chat: null } });
    }
  }

  async function searchUsers(value: string, background: boolean) {
    const request = ++searchRequest;
    const query = value.trim();
    const length = [...query].length;
    if (length < 2 || length > 100) {
      if (!background) store.update({ dialogSearch: { status: "idle", query: value, users: [] } });
      return;
    }

    if (!background) store.update({ dialogSearch: { status: "loading", query: value, users: [] } });
    try {
      const users = await api.searchUsers(query);
      if (request === searchRequest) store.update({ dialogSearch: { status: "ready", query: value, users } });
    } catch (error) {
      if (request !== searchRequest) return;
      const code = ConnectError.from(error).code;
      if (background && code !== Code.Unauthenticated && code !== Code.PermissionDenied) return;
      const status = errorStatus(error);
      store.update({ dialogSearch: {
        status: status === "not_found" ? "error" : status,
        query: status === "unauthenticated" ? "" : value,
        users: [],
      } });
    }
  }

  async function refreshDialogs() {
    const userSession = session;
    const list = listRequest;
    const card = cardRequest;
    const search = searchRequest;
    const chatId = activeChatId;
    const query = store.getState().dialogSearch.query;
    // Let an initial load or a user-requested page finish before replaying its scope.
    await Promise.all([
      pendingList?.then(refreshList) ?? refreshList(),
      pendingCard?.then(refreshCard) ?? refreshCard(),
      pendingSearch?.then(refreshSearch) ?? refreshSearch(),
    ]);

    async function refreshList() {
      if (session === userSession && observedLists && list === listRequest) await readDialogs(false, true);
    }
    async function refreshCard() {
      if (session === userSession && chatId && chatId === activeChatId && card === cardRequest) await readDialog(chatId, true);
    }
    async function refreshSearch() {
      if (session === userSession && observedLists && search === searchRequest) await searchUsers(query, true);
    }
  }

  return {
    resetDialogs() { clearDialogs("idle"); },
    loadDialogs,
    refreshDialogs,
    suspendMembership(chatId: string) {
      if (activeChatId !== chatId) {
        if (store.getState().drafts[chatId]) onAccessLost?.(chatId);
        return;
      }
      cardRequest += 1;
      pendingCard = undefined;
      store.update({ dialogCard: { status: "loading", chat: null } });
    },
    async findGroupUsers(query: string) {
      return api.searchUsers(query);
    },
    async createGroup(name: string, ids: string[], key: string) {
      if (!groups) throw new ConnectError("groups unavailable", Code.Unimplemented);
      const requestSession = session;
      const chat = await groups.createGroup(name, ids, key);
      if (requestSession !== session) return null;
      store.update((state) => ({
        chats: [chat, ...state.chats.filter(({ id }) => id !== chat.id)],
      }));
      void loadDialogs();
      return chat.id;
    },
    async changeGroup(chatId: string, command: GroupCommand) {
      if (!groups) throw new ConnectError("groups unavailable", Code.Unimplemented);
      const requestSession = session;
      await groups.changeGroup(chatId, command);
      if (requestSession !== session) return false;
      if (command.kind === "leave") {
        if (activeChatId === chatId) {
          cardRequest += 1;
          pendingCard = undefined;
        }
        removeChat(chatId);
      }
      await refreshDialogs();
      return requestSession === session && activeChatId === chatId;
    },
    observeDialogs() {
      observedLists += 1;
      return () => {
        observedLists -= 1;
        if (observedLists === 0) {
          listRequest += 1;
          searchRequest += 1;
          pendingList = pendingSearch = undefined;
        }
      };
    },
    closeDialog(chatId: string) {
      if (activeChatId === chatId) {
        activeChatId = null;
        pendingCard = undefined;
        cardRequest += 1;
      }
    },
    async loadDialog(chatId: string): Promise<void> {
      activeChatId = chatId;
      const request = readDialog(chatId, false);
      pendingCard = request;
      await request;
      if (pendingCard === request) pendingCard = undefined;
    },
    async searchDialogUsers(value: string): Promise<void> {
      const request = searchUsers(value, false);
      pendingSearch = request;
      await request;
      if (pendingSearch === request) pendingSearch = undefined;
    },
    async openDirectChat(peerId: string): Promise<string | null> {
      if (store.getState().directChatStatus === "loading") return null;
      const requestSession = session;
      store.update({ directChatStatus: "loading" });
      try {
        const chat = await api.createDirectChat(peerId);
        if (requestSession !== session) return null;
        searchRequest += 1;
        store.update((state) => ({
          selectedChatId: chat.id,
          chats: state.chats.some((item) => item.id === chat.id)
            ? state.chats.map((item) => item.id === chat.id ? chat : item)
            : [chat, ...state.chats],
          directChatStatus: "ready",
          dialogSearch: { status: "idle", query: "", users: [] },
        }));
        void loadDialogs();
        return chat.id;
      } catch (error) {
        if (requestSession === session) store.update({ directChatStatus: errorStatus(error) });
        return null;
      }
    },
  };
}

export type DialogActions = ReturnType<typeof createDialogActions>;
