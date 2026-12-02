import { Code, ConnectError, createClient, type Transport } from "@connectrpc/connect";
import { createConnectTransport } from "@connectrpc/connect-web";
import { AuthService } from "@api/molotalk/v1/auth_pb";
import { ChatService, GroupMemberRole } from "@api/molotalk/v1/chat_pb";
import { ChatKind, MemberRole, type Chat } from "@api/molotalk/v1/types_pb";

import type { ChatSummary, GroupMember } from "../state/store";
import type { DialogApi, DialogSession, GroupApi } from "./ports";

interface DialogApiOptions {
  transport?: Transport;
  session(): DialogSession | null | Promise<DialogSession | null>;
}

export function createDialogApi({ transport, session }: DialogApiOptions): DialogApi & GroupApi {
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
        .map(({ id, displayName, username, avatarAttachmentId }) => ({ id, displayName, username, avatarAttachmentId }));
    },
    async createDirectChat(peerUserId) {
      const { userId, options } = await authenticated();
      const response = await chat.createDirectChat({ peerUserId }, options);
      return summary(response.chat, userId);
    },
    async createGroup(name, memberIds, clientRequestId) {
      const { userId, options } = await authenticated();
      const response = await chat.createGroupChat({ name, memberIds, clientRequestId }, options);
      return summary(response.chat, userId);
    },
    async changeGroup(chatId, command) {
      const { options } = await authenticated();
      switch (command.kind) {
        case "add":
          await chat.addGroupMember({ chatId, userId: command.userId }, options);
          break;
        case "remove":
          await chat.removeGroupMember({ chatId, userId: command.userId }, options);
          break;
        case "role":
          await chat.setGroupMemberRole({ chatId, userId: command.userId,
            role: command.role === "admin" ? GroupMemberRole.ADMIN : GroupMemberRole.MEMBER }, options);
          break;
        case "leave":
          await chat.leaveGroup({ chatId }, options);
          break;
      }
    },
  };
}

function summary(chat: Chat | undefined, userId: string): ChatSummary {
  if (!chat) {
    throw new ConnectError("chat is missing in the response", Code.DataLoss);
  }

  const kind = chat.kind === ChatKind.GROUP ? "group" : "direct";
  const peer = kind === "direct" ? chat.members.find(({ user }) => user && user.id !== userId)?.user : undefined;
  const title = kind === "group"
    ? (chat.name ?? "Групповой диалог")
    : (peer?.displayName ?? "Личный диалог");
  const result: ChatSummary = { id: chat.id, title, kind, lastMessageId: chat.lastMessageId,
    unreadCount: chat.unreadCount, avatarAttachmentId: peer?.avatarAttachmentId, ...(peer ? { peerId: peer.id } : {}) };
  if (kind === "group") {
    result.members = chat.members.flatMap(({ user, role }): GroupMember[] => user ? [{
      id: user.id, displayName: user.displayName, username: user.username, avatarAttachmentId: user.avatarAttachmentId,
      role: role === MemberRole.OWNER ? "owner" : role === MemberRole.ADMIN ? "admin" : "member",
    }] : []);
  }
  return result;
}
