import { createClient, Code, ConnectError, type Transport } from "@connectrpc/connect";
import { create } from "@bufbuild/protobuf";
import { timestampMs } from "@bufbuild/protobuf/wkt";
import { ChatService, GetMessagesRequestSchema } from "@api/molotalk/v1/chat_pb";
import { MessageQueryMode, type Message, type ReceiptSummary as WireReceiptSummary } from "@api/molotalk/v1/types_pb";

import type { ChatMessage, ReceiptSummary } from "../state/store";
import type { DialogSession, MessageApi, ReceiptApi } from "./ports";

const modes = {
  before: MessageQueryMode.BEFORE,
  after: MessageQueryMode.AFTER,
  range: MessageQueryMode.RANGE,
} as const;

export function receiptSummaryFromWire(summary: WireReceiptSummary): ReceiptSummary {
  return { recipients: summary.recipientCount, delivered: summary.deliveredCount, read: summary.readCount };
}

export function messageFromWire(message: Message): ChatMessage {
  return {
    id: message.id,
    chatId: message.chatId,
    clientId: message.clientMessageId,
    authorId: message.authorId,
    authorName: message.author?.displayName ?? "",
    authorAvatarId: message.author?.avatarAttachmentId,
    text: message.deletedAt ? undefined : message.text,
    revision: message.revision,
    deleted: message.deletedAt !== undefined,
    createdAt: message.createdAt ? timestampMs(message.createdAt) : 0,
    editedAt: message.editedAt ? timestampMs(message.editedAt) : undefined,
    receiptSummary: message.receiptSummary && receiptSummaryFromWire(message.receiptSummary),
    attachments: message.deletedAt ? undefined : message.attachments.map(({ id, filename, contentType, sizeBytes, hasThumbnail }) =>
      ({ id, filename, contentType, sizeBytes, hasThumbnail })),
    attachmentsLinked: !message.deletedAt && message.attachmentsLinked,
  };
}

export function createMessageApi(transport: Transport, session: () => Promise<DialogSession | null>): MessageApi & ReceiptApi {
  const client = createClient(ChatService, transport);
  async function authorized(signal?: AbortSignal) {
    const current = await session();
    if (!current) throw new ConnectError("session required", Code.Unauthenticated);
    return { signal, timeoutMs: 8_000, headers: { Authorization: "Bearer " + current.accessToken } };
  }
  return {
    async send(chatId, clientId, text, attachmentIds, signal) {
      const response = await client.sendMessage({ chatId, clientMessageId: clientId, text, attachmentIds }, await authorized(signal));
      if (!response.message) throw new ConnectError("message missing", Code.DataLoss);
      return messageFromWire(response.message);
    },
    async edit(chatId, messageId, expectedRevision, text) {
      const response = await client.editMessage({ chatId, messageId, expectedRevision, text }, await authorized());
      if (!response.message) throw new ConnectError("message missing", Code.DataLoss);
      return messageFromWire(response.message);
    },
    async remove(chatId, messageId) {
      const response = await client.deleteMessage({ chatId, messageId }, await authorized());
      return { id: response.messageId, revision: response.revision };
    },
    async confirmDelivery(chatId, messageIds, signal) {
      await client.confirmDelivery({ chatId, messageIds }, await authorized(signal));
    },
    async markRead(chatId, messageIds, signal) {
      const { readState } = await client.markRead({ chatId, messageIds }, await authorized(signal));
      if (!readState) throw new ConnectError("read state missing", Code.DataLoss);
      return readState;
    },
    async getReadStates(signal) {
      const { states } = await client.getReadStates({}, await authorized(signal));
      return states;
    },
    async read(chatId, query, signal) {
      const request = create(GetMessagesRequestSchema, { chatId, limit: 50 });
      if (query.kind === "cursor") request.cursor = query.cursor;
      if (query.kind === "before" || query.kind === "range") request.toMessageId = query.to;
      if (query.kind === "after" || query.kind === "range") request.fromMessageId = query.from;
      if (query.kind !== "latest" && query.kind !== "cursor") request.mode = modes[query.kind];
      const response = await client.getMessages(request, await authorized(signal));
      return { messages: response.messages.map(messageFromWire), cursor: response.nextCursor };
    },
  };
}
