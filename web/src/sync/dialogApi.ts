import { Code, ConnectError, createClient, type Transport } from "@connectrpc/connect";
import { createConnectTransport } from "@connectrpc/connect-web";
import { AuthService } from "@api/molotalk/v1/auth_pb";
import { ChatService } from "@api/molotalk/v1/chat_pb";
import { ChatKind, type Chat } from "@api/molotalk/v1/types_pb";

import type { ChatSummary } from "../state/store";
import type { DialogApi, DialogSession } from "./ports";

interface DialogApiOptions {
  transport?: Transport;
  session(): DialogSession | null | Promise<DialogSession | null>;
}

export function createDialogApi({ transport, session }: DialogApiOptions): DialogApi {
  const connect = transport ?? createConnectTransport({ baseUrl: window.location.origin });
  const auth = createClient(AuthService, connect);
  const chat = createClient(ChatService, connect);

  async function authenticated() {
    const current = await session();
    if (!current?.accessToken) {
      throw new ConnectError("session required", Code.Unauthenticated);
    }
    return {
      userId: current.userId,
      options: { headers: { Authorization: "Bearer " + current.accessToken }, timeoutMs: 8_000 },
    };
  }

  return {
    async listChats(cursor) {
      const { userId, options } = await authenticated();
      const response = await chat.listChats({ cursor }, options);
      return { chats: response.chats.map((item) => summary(item, userId)), nextCursor: response.nextCursor };
    },
    async getChat(chatId) {
      const { userId, options } = await authenticated();
      const response = await chat.getChat({ chatId }, options);
      return summary(response.chat, userId);
    },
    async searchUsers(query) {
      const { userId, options } = await authenticated();
      const response = await auth.searchUsers({ query }, options);
      return response.users.filter((user) => user.id !== userId)
        .map(({ id, displayName, username }) => ({ id, displayName, username }));
    },
    async createDirectChat(peerUserId) {
      const { userId, options } = await authenticated();
      const response = await chat.createDirectChat({ peerUserId }, options);
      return summary(response.chat, userId);
    },
  };
}

function summary(chat: Chat | undefined, userId: string): ChatSummary {
  if (!chat) {
    throw new ConnectError("chat is missing in the response", Code.DataLoss);
  }

  const kind = chat.kind === ChatKind.GROUP ? "group" : "direct";
  const title = kind === "group"
    ? (chat.name ?? "Групповой диалог")
    : (chat.members.find(({ user }) => user && user.id !== userId)?.user?.displayName ?? "Личный диалог");
  return { id: chat.id, title, kind, lastMessageId: chat.lastMessageId, unreadCount: chat.unreadCount };
}
