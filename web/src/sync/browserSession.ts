import type { SessionTokens } from "./ports";

export type SessionRecord =
  | ({ state: "ready" } & SessionTokens)
  | { state: "refreshing"; sessionId: string };

export interface SessionStorage {
  read(): SessionRecord | null;
  write(record: SessionRecord | null): void;
  subscribe(listener: () => void): () => void;
}

export interface SessionLock {
  run<T>(operation: () => Promise<T>): Promise<T>;
}

export interface SessionEnvironment {
  storage: SessionStorage;
  lock: SessionLock;
  now(): number;
}

const sessionKey = "molotalk.auth.session.v1";

function parseRecord(raw: string | null): SessionRecord | null {
  if (raw === null) {
    return null;
  }
  try {
    const record: unknown = JSON.parse(raw);
    if (!record || typeof record !== "object" || !("state" in record)
      || !("sessionId" in record) || typeof record.sessionId !== "string" || !record.sessionId) {
      return null;
    }
    const { sessionId } = record;
    if (record.state === "refreshing") {
      return { state: "refreshing", sessionId };
    }
    if (record.state === "ready"
      && "accessToken" in record && typeof record.accessToken === "string" && record.accessToken
      && "refreshToken" in record && typeof record.refreshToken === "string" && record.refreshToken
      && "accessExpiresAt" in record && typeof record.accessExpiresAt === "number" && Number.isSafeInteger(record.accessExpiresAt)
      && "refreshExpiresAt" in record && typeof record.refreshExpiresAt === "number" && Number.isSafeInteger(record.refreshExpiresAt)) {
      return {
        state: "ready",
        sessionId,
        accessToken: record.accessToken,
        refreshToken: record.refreshToken,
        accessExpiresAt: record.accessExpiresAt,
        refreshExpiresAt: record.refreshExpiresAt,
      };
    }
  } catch {
    return null;
  }
  return null;
}

export function createBrowserSession(): SessionEnvironment {
  return {
    now: Date.now,
    storage: {
      read: () => parseRecord(window.localStorage.getItem(sessionKey)),
      write(record) {
        if (record) {
          window.localStorage.setItem(sessionKey, JSON.stringify(record));
        } else {
          window.localStorage.removeItem(sessionKey);
        }
      },
      subscribe(listener) {
        function onStorage(event: StorageEvent) {
          if (event.key === sessionKey || event.key === null) {
            listener();
          }
        }
        window.addEventListener("storage", onStorage);
        return () => window.removeEventListener("storage", onStorage);
      },
    },
    lock: {
      async run(operation) {
        const locks = window.navigator.locks;
        if (!locks) {
          throw new Error("session lock unavailable");
        }
        return locks.request(sessionKey, operation);
      },
    },
  };
}
