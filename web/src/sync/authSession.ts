import { createInitialState, type Profile, type SessionNotice, type Store } from "../state/store";
import { AuthError } from "./authError";
import type { SessionEnvironment, SessionRecord } from "./browserSession";
import type { ApiPort, Credentials, DialogSession, GatewaySession, PasswordChange, Registration, SessionTokens } from "./ports";

export interface SessionActions {
  register(input: Registration): Promise<void>;
  login(input: Credentials): Promise<void>;
  loadProfile(): Promise<void>;
  updateProfile(displayName: string): Promise<void>;
  changePassword(input: PasswordChange): Promise<void>;
  logout(): Promise<void>;
}

interface SessionDependencies extends SessionEnvironment {
  api: ApiPort;
  store: Store;
  stopRealtime(): void;
  startRealtime?(): void;
  clearDialogs?(): void;
}

// Refresh reached the point where the old token cannot be submitted again.
// An uncertain outcome requires reauthentication, even during explicit logout.
class RefreshUncertain extends Error {}

function isUnauthenticated(error: unknown) {
  return error instanceof AuthError && error.reason === "unauthenticated";
}

export function createAuthSession({ api, store, storage, lock, now, stopRealtime, startRealtime, clearDialogs }: SessionDependencies) {
  let sessionId: string | null = null;
  let unsubscribe: (() => void) | undefined;
  let lifecycle = 0;
  let profileRequest = 0;
  let profileVersion = 0;
  let checkingProfile = false;

  function setSession(nextId: string | null, notice: SessionNotice | null = null) {
    const state = store.getState();
    const clearProtected = sessionId !== null && sessionId !== nextId || state.profile !== null;
    if (nextId !== sessionId || state.profile) {
      stopRealtime();
    }
    sessionId = nextId;
    if (clearProtected) {
      clearDialogs?.();
    }
    store.update({
      ...(clearProtected ? {
        chats: createInitialState().chats,
        selectedChatId: null,
        messages: {},
        lastEventType: null,
        error: null,
      } : {}),
      session: nextId ? "restoring" : "anonymous",
      sessionNotice: notice,
      profile: null,
    });
  }

  function accessIsCurrent(record: SessionRecord | null): record is SessionRecord & SessionTokens {
    const time = now();
    return record?.state === "ready" && time < record.accessExpiresAt && time < record.refreshExpiresAt;
  }

  // Call only inside the shared lock. Re-read storage because a different tab
  // may have rotated or logged out while this operation was waiting.
  async function currentTokens(expectedId: string, rejectedAccess?: string): Promise<SessionTokens | null> {
    const record = storage.read();
    if (record?.sessionId !== expectedId) {
      return null;
    }
    if (record.state === "refreshing") {
      storage.write(null);
      throw new RefreshUncertain();
    }
    if (now() >= record.refreshExpiresAt) {
      storage.write(null);
      return null;
    }
    if (now() < record.accessExpiresAt && record.accessToken !== rejectedAccess) {
      return record;
    }

    storage.write({ state: "refreshing", sessionId: expectedId });
    let tokens: SessionTokens;
    try {
      tokens = await api.refreshToken(record.refreshToken);
      if (tokens.sessionId !== expectedId) {
        throw new RefreshUncertain();
      }
    } catch (error) {
      storage.write(null);
      if (isUnauthenticated(error)) {
        return null;
      }
      throw new RefreshUncertain();
    }
    storage.write({ ...tokens, state: "ready" });
    return tokens;
  }

  function syncSession() {
    try {
      const record = storage.read();
      if (!record) {
        if (sessionId !== null || store.getState().session === "restoring") {
          profileRequest += 1;
          checkingProfile = false;
          setSession(null);
        }
      } else if (sessionId !== record.sessionId || (!checkingProfile
        && (record.state === "refreshing" || store.getState().session !== "authenticated"))) {
        void loadProfile();
      }
    } catch {
      profileRequest += 1;
      checkingProfile = false;
      setSession(null, "session_unavailable");
    }
  }

  function finishWithoutTokens(request: number, notice: SessionNotice) {
    if (request !== profileRequest) {
      return;
    }
    if (storage.read()) {
      syncSession();
    } else {
      setSession(null, notice);
    }
  }

  async function loadProfile() {
    const request = ++profileRequest;
    checkingProfile = true;
    try {
      const record = storage.read();
      if (!record) {
        setSession(null);
        return;
      }
      const id = record.sessionId;
      if (sessionId !== id) {
        setSession(id);
      }
      let tokens = accessIsCurrent(record) ? record : await lock.run(() => currentTokens(id));
      if (!tokens) {
        finishWithoutTokens(request, "session_expired");
        return;
      }

      let profile;
      const version = profileVersion;
      try {
        profile = await api.getMe(tokens.accessToken);
      } catch (error) {
        if (!isUnauthenticated(error) || request !== profileRequest) {
          throw error;
        }
        const rejectedAccess = tokens.accessToken;
        tokens = await lock.run(() => currentTokens(id, rejectedAccess));
        if (!tokens) {
          finishWithoutTokens(request, "session_expired");
          return;
        }
        profile = await api.getMe(tokens.accessToken);
      }

      if (request !== profileRequest) {
        return;
      }
      const current = storage.read();
      if (current?.sessionId !== id) {
        syncSession();
        return;
      }
      if (current.state === "refreshing") {
        // The other tab may have disappeared during its refresh. Wait for its
        // lock before trusting this session, even though GetMe already returned.
        const latest = await lock.run(() => currentTokens(id));
        if (!latest) {
          finishWithoutTokens(request, "session_expired");
          return;
        }
      }
      if (request === profileRequest) {
        if (storage.read()?.sessionId !== id) {
          syncSession();
        } else {
          const currentProfile = version === profileVersion;
          if (currentProfile) profileVersion += 1;
          store.update({
            ...(currentProfile ? { profile } : {}),
            session: "authenticated", sessionNotice: null, error: null,
          });
          startRealtime?.();
        }
      }
    } catch (error) {
      if (request !== profileRequest) {
        return;
      }
      if (error instanceof RefreshUncertain) {
        setSession(null, "session_expired");
      } else if (isUnauthenticated(error)) {
        setSession(null, "session_unavailable");
      } else if (store.getState().session === "authenticated") {
        store.update({ error: "profile_request_failed" });
      } else {
        setSession(null, "session_unavailable");
      }
    } finally {
      if (request === profileRequest) {
        checkingProfile = false;
      }
    }
  }

  function isCurrent(current: GatewaySession, caller: number) {
    const state = store.getState();
    return caller === lifecycle && sessionId === current.id && storage.read()?.sessionId === current.id
      && state.profile?.id === current.userId && state.session === "authenticated" && !state.logoutPending;
  }

  async function refreshProfile(rejectedAccess?: string, observed = () => true) {
    const caller = lifecycle;
    const version = profileVersion;
    const request = profileRequest;
    try {
      let current = await gatewaySession(rejectedAccess);
      if (!current || !observed() || !isCurrent(current, caller)) return;
      let profile;
      try {
        profile = await api.getMe(current.accessToken);
      } catch (error) {
        if (rejectedAccess !== undefined || !observed() || !isUnauthenticated(error) || !isCurrent(current, caller)) return;
        const renewed = await gatewaySession(current.accessToken);
        if (!renewed || renewed.id !== current.id || !isCurrent(renewed, caller)) return;
        current = renewed;
        profile = await api.getMe(current.accessToken);
      }
      if (observed() && version === profileVersion && request === profileRequest
        && profile.id === current.userId && isCurrent(current, caller)) {
        profileVersion += 1;
        store.update({ profile });
      }
    } catch {
      // Background reads leave the last confirmed profile in place.
    }
  }

  async function changeOwnProfile<T>(write: (accessToken: string) => Promise<T>,
    apply?: (result: T, current: GatewaySession) => void, expectedSession?: string) {
    const caller = lifecycle;
    try {
      const current = await gatewaySession();
      if (!current || !isCurrent(current, caller) || expectedSession && current.id !== expectedSession) {
        throw new AuthError("unauthenticated");
      }
      try {
        const result = await write(current.accessToken);
        if (!isCurrent(current, caller)) throw new AuthError("unauthenticated");
        apply?.(result, current);
      } catch (error) {
        if (isUnauthenticated(error) && isCurrent(current, caller)) {
          void refreshProfile(current.accessToken);
        }
        throw error;
      }
    } catch (error) {
      throw error instanceof AuthError ? error : new AuthError("unavailable");
    }
  }

  function applyProfile(profile: Profile, current: GatewaySession) {
    if (profile.id !== current.userId) throw new AuthError("unavailable");
    profileVersion += 1;
    store.update({ profile });
  }

  async function signIn(request: () => Promise<SessionTokens>) {
    const caller = lifecycle;
    try {
      const initialId = storage.read()?.sessionId;
      await lock.run(async () => {
        if (caller !== lifecycle || storage.read()?.sessionId !== initialId) {
          return;
        }
        const tokens = await request();
        storage.write({ ...tokens, state: "ready" });
      });
    } catch (error) {
      if (error instanceof AuthError) {
        throw error;
      }
      throw new AuthError("session_unavailable");
    }
    if (caller === lifecycle) {
      await loadProfile();
    }
  }

  async function logout() {
    const id = sessionId;
    if (!id || store.getState().logoutPending) {
      return;
    }
    const caller = lifecycle;
    store.update({ logoutPending: true, sessionNotice: null });
    try {
      await lock.run(async () => {
        let tokens = await currentTokens(id);
        if (!tokens) {
          return;
        }
        try {
          await api.logout(tokens.accessToken);
        } catch (error) {
          if (!isUnauthenticated(error)) {
            throw error;
          }
          tokens = await currentTokens(id, tokens.accessToken);
          if (!tokens) {
            return;
          }
          await api.logout(tokens.accessToken);
        }
        storage.write(null);
      });
      if (caller === lifecycle) {
        syncSession();
      }
    } catch (error) {
      if (caller === lifecycle) {
        if (error instanceof RefreshUncertain && sessionId === id) {
          profileRequest += 1;
          checkingProfile = false;
          setSession(null, "logout_unconfirmed");
        } else if (sessionId === id) {
          store.update({ sessionNotice: "logout_failed" });
        }
      }
    } finally {
      if (caller === lifecycle) {
        store.update({ logoutPending: false });
      }
    }
  }

  const actions: SessionActions = {
    login: (input) => signIn(() => api.login(input)),
    register: (input) => signIn(() => api.register(input)),
    loadProfile,
    updateProfile: (displayName) => changeOwnProfile(
      (accessToken) => api.updateProfile(accessToken, displayName),
      applyProfile,
    ),
    changePassword: (input) => changeOwnProfile((accessToken) => api.changePassword(accessToken, input)),
    logout,
  };

  async function gatewaySession(rejectedAccess?: string): Promise<GatewaySession | null> {
    const id = sessionId;
    const profile = store.getState().profile;
    const caller = lifecycle;
    if (!id || !profile) {
      return null;
    }

    let tokens: SessionTokens | null = null;
    try {
      const record = storage.read();
      tokens = record?.sessionId === id && accessIsCurrent(record) && record.accessToken !== rejectedAccess
        ? record
        : await lock.run(() => currentTokens(id, rejectedAccess));
    } catch (error) {
      if (!(error instanceof RefreshUncertain)) {
        throw error;
      }
    }
    if (caller !== lifecycle || sessionId !== id) {
      return null;
    }
    if (!tokens || storage.read()?.sessionId !== id) {
      syncSession();
      return null;
    }
    return { id, userId: profile.id, accessToken: tokens.accessToken, expiresAt: tokens.accessExpiresAt };
  }

  return {
    actions,
    updateAvatar(attachmentId: string | null, expectedSession: string, signal?: AbortSignal) {
      return changeOwnProfile((token) => api.updateAvatar(token, attachmentId, signal), applyProfile, expectedSession);
    },
    refreshProfile,
    gatewaySession,
    async dialogSession(): Promise<DialogSession | null> {
      const session = await gatewaySession();
      return session ? { userId: session.userId, accessToken: session.accessToken } : null;
    },
    async revokeGatewaySession(id: string) {
      if (sessionId !== id) return;
      await lock.run(async () => {
        if (storage.read()?.sessionId === id) storage.write(null);
      });
      if (sessionId === id && !storage.read()) {
        profileRequest += 1;
        checkingProfile = false;
        setSession(null, "session_expired");
      }
    },
    start() {
      if (!unsubscribe) {
        unsubscribe = storage.subscribe(syncSession);
        void loadProfile();
      }
    },
    stop() {
      unsubscribe?.();
      unsubscribe = undefined;
      lifecycle += 1;
      profileRequest += 1;
      checkingProfile = false;
      if (store.getState().logoutPending) {
        store.update({ logoutPending: false });
      }
    },
  };
}
