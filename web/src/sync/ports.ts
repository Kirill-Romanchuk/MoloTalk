import type { GatewayEnvelope } from "@api/molotalk/v1/gateway_pb";

import type { ChatSummary, Profile } from "../state/store";

// Порты — единственная точка, через которую слой обмена говорит с транспортом.
// UI об этих интерфейсах не знает: он вызывает действия приложения.

export interface ApiPort {
  register(input: Registration): Promise<SessionTokens>;
  login(input: Credentials): Promise<SessionTokens>;
  getMe(accessToken: string): Promise<Profile>;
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
