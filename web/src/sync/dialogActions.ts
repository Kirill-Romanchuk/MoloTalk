import { Code, ConnectError } from "@connectrpc/connect";

import type { DialogRequestStatus, Store } from "../state/store";
import type { DialogApi } from "./ports";

export function createDialogActions(store: Store, api: DialogApi) {
  let session = 0;
  let listRequest = 0;
  let cardRequest = 0;
  let searchRequest = 0;

  function clearDialogs(status: "idle" | "unauthenticated") {
    session += 1;
    listRequest += 1;
    cardRequest += 1;
    searchRequest += 1;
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

  async function loadDialogs(more = false): Promise<void> {
    const current = store.getState().dialogList;
    const cursor = more ? current.cursor : undefined;
    if (more && (!cursor || current.status === "loading")) {
      return;
    }

    const request = ++listRequest;
    store.update({ dialogList: { status: "loading", cursor } });
    try {
      const page = await api.listChats(cursor);
      if (request !== listRequest) return;
      store.update((state) => {
        const chats = new Map((more ? state.chats : []).map((chat) => [chat.id, chat]));
        for (const chat of page.chats) chats.set(chat.id, chat);
        return { chats: [...chats.values()], dialogList: { status: "ready", cursor: page.nextCursor } };
      });
    } catch (error) {
      if (request !== listRequest) return;
      const status = errorStatus(error);
      store.update({ dialogList: {
        status: status === "not_found" ? "error" : status,
        cursor: status === "unauthenticated" ? undefined : cursor,
      } });
    }
  }

  return {
    resetDialogs() { clearDialogs("idle"); },
    loadDialogs,
    async loadDialog(chatId: string): Promise<void> {
      const request = ++cardRequest;
      store.update(({ dialogCard }) => ({
        selectedChatId: chatId,
        dialogCard: { status: "loading", chat: dialogCard.chat?.id === chatId ? dialogCard.chat : null },
      }));
      try {
        const chat = await api.getChat(chatId);
        if (request === cardRequest) store.update({ dialogCard: { status: "ready", chat } });
      } catch (error) {
        if (request !== cardRequest) return;
        const status = errorStatus(error);
        store.update((state) => ({
          dialogCard: { status, chat: null },
          ...(status === "not_found" ? { chats: state.chats.filter(({ id }) => id !== chatId) } : {}),
        }));
      }
    },
    async searchDialogUsers(value: string): Promise<void> {
      const request = ++searchRequest;
      const query = value.trim();
      const length = [...query].length;
      if (length < 2 || length > 100) {
        store.update({ dialogSearch: { status: "idle", query: value, users: [] } });
        return;
      }

      store.update({ dialogSearch: { status: "loading", query: value, users: [] } });
      try {
        const users = await api.searchUsers(query);
        if (request === searchRequest) store.update({ dialogSearch: { status: "ready", query: value, users } });
      } catch (error) {
        if (request !== searchRequest) return;
        const status = errorStatus(error);
        store.update({ dialogSearch: {
          status: status === "not_found" ? "error" : status,
          query: status === "unauthenticated" ? "" : value,
          users: [],
        } });
      }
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
