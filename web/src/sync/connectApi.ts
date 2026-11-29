import { timestampMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError, createClient, type Transport } from "@connectrpc/connect";
import { createConnectTransport } from "@connectrpc/connect-web";
import { AuthService } from "@api/molotalk/v1/auth_pb";
import type { SessionTokens as WireTokens } from "@api/molotalk/v1/types_pb";

import { AuthError } from "./authError";
import { passwordRules } from "./passwordPolicy";
import type { ApiPort, Credentials, SessionTokens } from "./ports";

export interface ConnectApiOptions {
  baseUrl?: string;
  transport?: Transport;
}

const timeoutMs = 10_000;

function mapAuthError(error: unknown): AuthError {
  const { code, rawMessage } = ConnectError.from(error);
  switch (code) {
    case Code.AlreadyExists:
      if (rawMessage === "username already exists") {
        return new AuthError("username_taken");
      }
      if (rawMessage === "email already exists") {
        return new AuthError("email_taken");
      }
      return new AuthError("unavailable");
    case Code.Unauthenticated:
      return new AuthError("unauthenticated");
    case Code.ResourceExhausted:
      return new AuthError("login_limited");
    case Code.InvalidArgument: {
      if (rawMessage === "username: invalid format") {
        return new AuthError("invalid_username");
      }
      if (rawMessage === "email: invalid format") {
        return new AuthError("invalid_email");
      }
      const prefix = "password policy: ";
      if (rawMessage.startsWith(prefix)) {
        const violations = rawMessage.slice(prefix.length).split("; ");
        const rules = passwordRules.filter((rule) =>
          violations.some((violation) => violation.startsWith(rule + ":")),
        );
        if (rules.length > 0) {
          return new AuthError("invalid_password", rules);
        }
      }
      return new AuthError("invalid_input");
    }
    default:
      return new AuthError("unavailable");
  }
}

async function authRequest<T>(request: () => Promise<T>): Promise<T> {
  try {
    return await request();
  } catch (error) {
    throw mapAuthError(error);
  }
}

function readTokens(tokens?: WireTokens): SessionTokens {
  if (!tokens?.sessionId || !tokens.accessToken || !tokens.refreshToken
    || !tokens.accessExpiresAt || !tokens.refreshExpiresAt) {
    throw new AuthError("unavailable");
  }
  return {
    sessionId: tokens.sessionId,
    accessToken: tokens.accessToken,
    refreshToken: tokens.refreshToken,
    accessExpiresAt: timestampMs(tokens.accessExpiresAt),
    refreshExpiresAt: timestampMs(tokens.refreshExpiresAt),
  };
}

function credentials(input: Credentials): Credentials {
  return { identifier: input.identifier.trim().toLowerCase(), password: input.password };
}

function authorized(accessToken: string) {
  return { timeoutMs, headers: { Authorization: `Bearer ${accessToken}` } };
}

// Производственный API-адаптер: типизированный клиент поверх публичного
// пакета #6. В тестах транспорт подменяется.
export function createConnectApi(options: ConnectApiOptions = {}): ApiPort {
  const transport =
    options.transport ?? createConnectTransport({ baseUrl: options.baseUrl ?? window.location.origin });
  const client = createClient(AuthService, transport);

  return {
    async register(input) {
      const response = await authRequest(() => client.register(
        { ...credentials(input), displayName: input.displayName, email: input.email.trim().toLowerCase() },
        { timeoutMs },
      ));
      return readTokens(response.tokens);
    },
    async login(input) {
      const response = await authRequest(() => client.login(credentials(input), { timeoutMs }));
      return readTokens(response.tokens);
    },
    async getMe(accessToken) {
      const response = await authRequest(() => client.getMe({}, authorized(accessToken)));
      const user = response.user;
      if (!user) {
        throw new AuthError("unavailable");
      }
      return { id: user.id, displayName: user.displayName, username: user.username };
    },
    async refreshToken(refreshToken) {
      const response = await authRequest(() => client.refreshToken({ refreshToken }, { timeoutMs }));
      return readTokens(response.tokens);
    },
    async logout(accessToken) {
      await authRequest(() => client.logout({ allSessions: false }, authorized(accessToken)));
    },
  };
}
