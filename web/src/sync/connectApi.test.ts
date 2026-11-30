import { Code, ConnectError, createRouterTransport } from "@connectrpc/connect";
import { AuthService } from "@api/molotalk/v1/auth_pb";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { describe, expect, it } from "vitest";

import { createConnectApi } from "./connectApi";

const userId = "01ARZ3NDEKTSV4RRFFQ69G5FA1";
const passwordChange = { currentPassword: "Previous1!", newPassword: "Next2!", newPasswordConfirmation: "Next2!" };
const tokens = {
  sessionId: "01ARZ3NDEKTSV4RRFFQ69G5FA2",
  accessToken: "test-access",
  refreshToken: "test-refresh",
  accessExpiresAt: 1_900_000_900_123,
  refreshExpiresAt: 1_902_592_000_456,
};

describe("connectApi", () => {
  it("uses only the existing profile fields and Bearer for settings mutations", async () => {
    const calls: string[] = [];
    const transport = createRouterTransport(({ service }) => service(AuthService, {
      updateProfile(req, { requestHeader }) {
        expect(requestHeader.get("authorization")).toBe("Bearer test-access");
        expect(req.displayName).toBe("Имя");
        expect(req.avatarAttachmentId).toBeUndefined();
        expect(req.clearAvatar).toBeUndefined();
        calls.push("name");
        return { user: { id: userId, displayName: "Имя", username: "alice", identifier: "discarded" } };
      },
      changePassword(req, { requestHeader }) {
        expect(requestHeader.get("authorization")).toBe("Bearer test-access");
        expect(req).toEqual({ $typeName: "molotalk.v1.ChangePasswordRequest", ...passwordChange });
        calls.push("password");
        return {};
      },
    }));
    const api = createConnectApi({ transport });
    await expect(api.updateProfile("test-access", "Имя")).resolves.toEqual({ id: userId, displayName: "Имя", username: "alice" });
    await expect(api.changePassword("test-access", passwordChange)).resolves.toBeUndefined();
    expect(calls).toEqual(["name", "password"]);
  });

  it.each([
    ["changePassword", "current_password: incorrect password", "incorrect_current_password"],
    ["changePassword", "new_password: must differ from the current password", "same_password"],
    ["changePassword", "new_password_confirmation: passwords do not match", "password_confirmation_mismatch"],
    ["changePassword", "password policy: F_Pwd_3: secret", "invalid_password"],
    ["updateProfile", "display_name: must contain a non-space character", "invalid_display_name"],
    ["updateProfile", "current_password: incorrect password", "invalid_input"],
    ["changePassword", "unknown sensitive diagnostic", "invalid_input"],
  ] as const)("maps %s errors using the allowed field codes", async (method, raw, reason) => {
    const transport = createRouterTransport(({ service }) => service(AuthService, {
      [method]() { throw new ConnectError(raw, Code.InvalidArgument); },
    }));
    const api = createConnectApi({ transport });
    const result = method === "updateProfile" ? api.updateProfile("test-access", "Имя") : api.changePassword("test-access", passwordChange);
    await expect(result).rejects.toMatchObject({
      message: reason, reason, rules: reason === "invalid_password" ? ["F_Pwd_3"] : [],
    });
  });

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
