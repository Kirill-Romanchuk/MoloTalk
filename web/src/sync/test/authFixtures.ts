import type { SessionEnvironment, SessionRecord } from "../browserSession";
import type { ApiPort, SessionTokens } from "../ports";

export const testTime = 1_900_000_000_000;
export const testProfile = { id: "user-a", displayName: "Alice" };
export const testTokens: SessionTokens = {
  sessionId: "session-a",
  accessToken: "access-a",
  refreshToken: "refresh-a",
  accessExpiresAt: testTime + 60_000,
  refreshExpiresAt: testTime + 86_400_000,
};

export function ready(tokens = testTokens): SessionRecord {
  return { ...tokens, state: "ready" };
}

export function authApi(overrides: Partial<ApiPort> = {}): ApiPort {
  function unexpected(): never {
    throw new Error("unexpected auth request");
  }
  return {
    getMe: async () => testProfile,
    updateProfile: unexpected,
    updateAvatar: unexpected,
    changePassword: unexpected,
    register: unexpected,
    login: unexpected,
    refreshToken: unexpected,
    logout: unexpected,
    ...overrides,
  };
}

export function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((complete) => { resolve = complete; });
  return { promise, resolve };
}

export function sharedSession(initial: SessionRecord | null = null) {
  let record = initial;
  let queue = Promise.resolve();
  const subscribers = new Set<Set<() => void>>();

  function tab(): SessionEnvironment {
    const own = new Set<() => void>();
    return {
      now: () => testTime,
      lock: {
        run<T>(operation: () => Promise<T>) {
          const result = queue.then(operation);
          queue = result.then(() => {}, () => {});
          return result;
        },
      },
      storage: {
        read: () => record && { ...record },
        write(next) {
          record = next && { ...next };
          for (const listeners of subscribers) {
            if (listeners !== own) {
              queueMicrotask(() => listeners.forEach((listener) => listener()));
            }
          }
        },
        subscribe(listener) {
          own.add(listener);
          subscribers.add(own);
          return () => {
            own.delete(listener);
            if (!own.size) {
              subscribers.delete(own);
            }
          };
        },
      },
    };
  }
  return { tab, read: () => record && { ...record } };
}
