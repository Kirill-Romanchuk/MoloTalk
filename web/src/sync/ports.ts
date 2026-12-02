import type { GatewayEnvelope } from "@api/molotalk/v1/gateway_pb";

import type { ChatMessage, ChatSummary, Profile } from "../state/store";

// Порты — единственная точка, через которую слой обмена говорит с транспортом.
// UI об этих интерфейсах не знает: он вызывает действия приложения.

export interface ApiPort {
  register(input: Registration): Promise<SessionTokens>;
  login(input: Credentials): Promise<SessionTokens>;
  getMe(accessToken: string): Promise<Profile>;
  updateProfile(accessToken: string, displayName: string): Promise<Profile>;
  updateAvatar(accessToken: string, attachmentId: string | null, signal?: AbortSignal): Promise<Profile>;
  changePassword(accessToken: string, input: PasswordChange): Promise<void>;
  refreshToken(refreshToken: string): Promise<SessionTokens>;
  logout(accessToken: string): Promise<void>;
}

export interface Credentials {
  identifier: string;
  password: string;
}

export interface Registration extends Credentials {
  displayName: string;
  email: string;
}

export interface PasswordChange {
  currentPassword: string;
  newPassword: string;
  newPasswordConfirmation: string;
}

export interface SessionTokens {
  sessionId: string;
  accessToken: string;
  refreshToken: string;
  accessExpiresAt: number;
  refreshExpiresAt: number;
}

export interface DialogSession {
  userId: string;
  accessToken: string;
}

export interface GatewaySession extends DialogSession {
  id: string;
  expiresAt: number;
}

export interface DialogPage {
  chats: ChatSummary[];
  nextCursor?: string;
}

export interface DialogApi {
  listChats(cursor?: string): Promise<DialogPage>;
  getChat(chatId: string): Promise<ChatSummary>;
  searchUsers(query: string): Promise<Profile[]>;
  createDirectChat(peerId: string): Promise<ChatSummary>;
}

export type GroupCommand =
  | { kind: "add" | "remove"; userId: string }
  | { kind: "role"; userId: string; role: "admin" | "member" }
  | { kind: "leave" };

export interface GroupApi {
  createGroup(name: string, memberIds: string[], clientRequestId: string): Promise<ChatSummary>;
  changeGroup(chatId: string, command: GroupCommand): Promise<void>;
}

export type MessageQuery =
  | { kind: "latest" }
  | { kind: "before"; to: string }
  | { kind: "after"; from: string }
  | { kind: "range"; from: string; to: string }
  | { kind: "cursor"; cursor: string };

export interface MessagePage {
  messages: ChatMessage[];
  cursor?: string;
}

export interface MessageApi {
  send(chatId: string, clientId: string, text: string, attachmentIds?: string[], signal?: AbortSignal): Promise<ChatMessage>;
  edit(chatId: string, messageId: string, expectedRevision: number, text: string): Promise<ChatMessage>;
  remove(chatId: string, messageId: string): Promise<{ id: string; revision: number }>;
  read(chatId: string, query: MessageQuery, signal: AbortSignal): Promise<MessagePage>;
}

export interface ReceiptApi {
  confirmDelivery(chatId: string, ids: string[], signal: AbortSignal): Promise<void>;
  markRead(chatId: string, ids: string[], signal: AbortSignal): Promise<ReadState>;
  getReadStates(signal: AbortSignal): Promise<ReadState[]>;
}

export interface ReadState {
  chatId: string;
  lastReadMessageId?: string;
  unreadCount: number;
}

// Серверные кадры Gateway: всё, что браузер получает от сервера, кроме ошибок.
export type ServerFrame = Extract<
  GatewayEnvelope["payload"],
  { case: "ready" | "heartbeatAck" | "serverEvent" }
>;

// Браузер отправляет только Identify и Heartbeat; сервер может присылать
// Ready, HeartbeatAck и ServerEvent.
export interface SocketHandlers {
  onFrame(frame: ServerFrame): void;
  onOpen?(): void;
  onUnknown?(): void;
  onClose?(code: number, reason: string): void;
  onError?(error: Error): void;
}

export type ClientFrame = Extract<
  GatewayEnvelope["payload"],
  { case: "identify" | "heartbeat" }
>;

export interface SocketPort {
  connect(handlers: SocketHandlers): () => void;
  send?(frame: ClientFrame): void;
}
