import { create } from "@bufbuild/protobuf";
import { Code, createRouterTransport } from "@connectrpc/connect";
import { AuthService } from "@api/molotalk/v1/auth_pb";
import { ChatService, GroupMemberRole } from "@api/molotalk/v1/chat_pb";
import { ChatKind, ChatSchema, MemberRole } from "@api/molotalk/v1/types_pb";
import { describe, expect, it, vi } from "vitest";

import { createDialogApi } from "./dialogApi";
import type { DialogSession } from "./ports";

const session = { userId: "alice", accessToken: "test-access" };
const peer = { id: "bob", displayName: "Bob", username: "bob", identifier: "bob@example.test" };
const dialog = create(ChatSchema, {
  id: "dialog",
  kind: ChatKind.DIRECT,
  members: [{ user: { id: session.userId, displayName: "Alice" } }, { user: peer }],
});

describe("dialog API", () => {
  it("passes the current session, calls the generated contracts and maps public data", async () => {
    const paths = vi.fn();
    const transport = createRouterTransport(({ service }) => {
      service(AuthService, {
        searchUsers: (request, context) => {
          paths(request.query, context.requestHeader.get("authorization"));
          return { users: [peer] };
        },
      });
      service(ChatService, {
        createDirectChat: (request) => {
          paths(request.peerUserId);
          return { chat: dialog };
        },
        getChat: (request) => {
          paths(request.chatId);
          return { chat: dialog };
        },
        listChats: (request) => {
          paths(request.cursor);
          return { chats: [dialog], nextCursor: "next" };
        },
      });
    });
    const api = createDialogApi({ transport, session: () => session });

    await expect(api.searchUsers("Bo")).resolves.toEqual([{ id: "bob", displayName: "Bob", username: "bob" }]);
    await expect(api.createDirectChat("bob")).resolves.toMatchObject({ id: "dialog", title: "Bob" });
    await expect(api.getChat("dialog")).resolves.toMatchObject({ id: "dialog", title: "Bob" });
    await expect(api.listChats("previous")).resolves.toMatchObject({ nextCursor: "next", chats: [{ id: "dialog" }] });
    expect(paths.mock.calls).toEqual([["Bo", "Bearer test-access"], ["bob"], ["dialog"], ["previous"]]);
  });

  it("refuses requests while there is no active session", async () => {
    let current: DialogSession | null = session;
    const call = vi.fn(() => ({ chats: [] }));
    const transport = createRouterTransport(({ service }) => service(ChatService, { listChats: call }));
    const api = createDialogApi({ transport, session: () => current });
    await expect(api.listChats()).resolves.toEqual({ chats: [], nextCursor: undefined });
    current = null;
    await expect(api.listChats()).rejects.toMatchObject({ code: Code.Unauthenticated });
    expect(call).toHaveBeenCalledTimes(1);
  });

  it("uses the five group RPCs and keeps only public roster fields", async () => {
    const group = create(ChatSchema, {
      id: "group", kind: ChatKind.GROUP, name: "Team",
      members: [{ user: peer, role: MemberRole.ADMIN }],
    });
    const calls = vi.fn();
    const transport = createRouterTransport(({ service }) => {
      service(ChatService, {
        createGroupChat: (request, context) => {
          calls("create", request.name, request.clientRequestId, request.memberIds, context.requestHeader.get("authorization"));
          return { chat: group };
        },
        addGroupMember: ({ chatId, userId }) => { calls("add", chatId, userId); return { chat: group }; },
        removeGroupMember: ({ chatId, userId }) => { calls("remove", chatId, userId); return { chat: group }; },
        setGroupMemberRole: ({ chatId, userId, role }) => { calls("role", chatId, userId, role); return { chat: group }; },
        leaveGroup: ({ chatId }) => { calls("leave", chatId); return { closed: true }; },
      });
    });
    const api = createDialogApi({ transport, session: () => session });
    await expect(api.createGroup("Team", ["bob"], "key")).resolves.toMatchObject({
      id: "group", title: "Team", kind: "group", members: [{ id: "bob", displayName: "Bob", username: "bob", role: "admin" }],
    });
    await api.changeGroup("group", { kind: "add", userId: "bob" });
    await api.changeGroup("group", { kind: "role", userId: "bob", role: "member" });
    await api.changeGroup("group", { kind: "remove", userId: "bob" });
    await api.changeGroup("group", { kind: "leave" });
    expect(calls.mock.calls).toEqual([
      ["create", "Team", "key", ["bob"], "Bearer test-access"],
      ["add", "group", "bob"], ["role", "group", "bob", GroupMemberRole.MEMBER],
      ["remove", "group", "bob"], ["leave", "group"],
    ]);
  });
});
