import { Code, ConnectError, createRouterTransport } from "@connectrpc/connect";
import { AuthService } from "@api/molotalk/v1/auth_pb";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { describe, expect, it } from "vitest";

import { createConnectApi } from "./connectApi";

const userId = "01ARZ3NDEKTSV4RRFFQ69G5FA1";
const tokens = {
  sessionId: "01ARZ3NDEKTSV4RRFFQ69G5FA2",
  accessToken: "test-access",
  refreshToken: "test-refresh",
  accessExpiresAt: 1_900_000_900_123,
  refreshExpiresAt: 1_902_592_000_456,
};

describe("connectApi", () => {
  it("uses the existing Auth payloads, Bearer headers and server expiry times", async () => {
    const wireTokens = {
      ...tokens,
      accessExpiresAt: timestampFromMs(tokens.accessExpiresAt),
      refreshExpiresAt: timestampFromMs(tokens.refreshExpiresAt),
    };
    const calls: string[] = [];
    const transport = createRouterTransport(({ service }) => {
      service(AuthService, {
        register(req, { requestHeader }) {
          expect(req).toMatchObject({ identifier: "alice", email: "alice@example.test", displayName: "Alice", password: "App#123" });
          expect(requestHeader.has("authorization")).toBe(false);
          calls.push("register");
          return { tokens: wireTokens };
        },
        login(req, { requestHeader }) {
          expect(req).toMatchObject({ identifier: "alice", password: "App#123" });
          expect(requestHeader.has("authorization")).toBe(false);
          calls.push("login");
          return { tokens: wireTokens };
        },
        getMe(_req, { requestHeader }) {
          expect(requestHeader.get("authorization")).toBe("Bearer test-access");
          calls.push("getMe");
          return { user: { id: userId, displayName: "Alice", username: "alice" } };
        },
        refreshToken(req, { requestHeader }) {
          expect(req.refreshToken).toBe("test-refresh");
          expect(requestHeader.has("authorization")).toBe(false);
          calls.push("refreshToken");
          return { tokens: wireTokens };
        },
        logout(req, { requestHeader }) {
          expect(req.allSessions).toBe(false);
          expect(requestHeader.get("authorization")).toBe("Bearer test-access");
          calls.push("logout");
          return {};
        },
      });
    });

    const api = createConnectApi({ transport });

    await expect(api.register({ identifier: " Alice ", email: " Alice@Example.TEST ", displayName: "Alice", password: "App#123" }))
      .resolves.toEqual(tokens);
    await expect(api.login({ identifier: " Alice ", password: "App#123" })).resolves.toEqual(tokens);
    await expect(api.getMe(tokens.accessToken)).resolves.toEqual({ id: userId, displayName: "Alice", username: "alice" });
    await expect(api.refreshToken(tokens.refreshToken)).resolves.toEqual(tokens);
    await expect(api.logout(tokens.accessToken)).resolves.toBeUndefined();
    expect(calls).toEqual(["register", "login", "getMe", "refreshToken", "logout"]);
  });

  it.each([
    { code: Code.AlreadyExists, reason: "username_taken", rules: [], message: "username already exists" },
    { code: Code.AlreadyExists, reason: "email_taken", rules: [], message: "email already exists" },
    { code: Code.AlreadyExists, reason: "unavailable", rules: [], message: "arbitrary secret" },
    { code: Code.InvalidArgument, reason: "invalid_username", rules: [], message: "username: invalid format" },
    { code: Code.InvalidArgument, reason: "invalid_email", rules: [], message: "email: invalid format" },
    { code: Code.Unauthenticated, reason: "unauthenticated", rules: [], message: "arbitrary secret" },
    { code: Code.ResourceExhausted, reason: "login_limited", rules: [], message: "arbitrary secret" },
    { code: Code.Unavailable, reason: "unavailable", rules: [], message: "arbitrary secret" },
    { code: Code.InvalidArgument, reason: "invalid_input", rules: [], message: "arbitrary secret F_Pwd_3:" },
    {
      code: Code.InvalidArgument,
      reason: "invalid_password",
      rules: ["F_Pwd_1", "F_Pwd_2", "F_Pwd_3"],
      message: "password policy: F_Pwd_1: arbitrary secret; F_Pwd_2: arbitrary secret; F_Pwd_3: arbitrary secret",
    },
  ])("maps $reason without passing the raw transport message", async ({ code, message, reason, rules }) => {
    const transport = createRouterTransport(({ service }) => {
      service(AuthService, {
        register: () => {
          throw new ConnectError(message, code);
        },
      });
    });

    const api = createConnectApi({ transport });

    await expect(api.register({ identifier: "alice", email: "alice@example.test", displayName: "Alice", password: "App#123" }))
      .rejects.toMatchObject({ message: reason, reason, rules });
  });

  it("rejects a successful wire response missing its required token pair", async () => {
    const transport = createRouterTransport(({ service }) => {
      service(AuthService, { refreshToken: () => ({}) });
    });
    await expect(createConnectApi({ transport }).refreshToken("test-refresh"))
      .rejects.toMatchObject({ reason: "unavailable" });
  });
});
