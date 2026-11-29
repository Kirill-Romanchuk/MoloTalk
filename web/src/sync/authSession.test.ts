import { describe, expect, it, vi } from "vitest";

import { createApp } from "../app/createApp";
import { AuthError } from "./authError";
import { createAuthSession } from "./authSession";
import { authApi, deferred, ready, sharedSession, testProfile, testTime, testTokens } from "./test/authFixtures";
import { createStore } from "../state/store";

const rotated = { ...testTokens, accessToken: "access-rotated", refreshToken: "refresh-rotated" };
const expiredAccess = { ...testTokens, accessExpiresAt: testTime };
const socket = { connect: () => () => {} };
const credentials = { identifier: "alice", password: "App#123" };

describe("browser auth session", () => {
  it("uses shared refresh for dialog calls after access expiry", async () => {
    const storage = sharedSession(ready());
    let time = testTime;
    const refreshToken = vi.fn(async () => ({ ...rotated, accessExpiresAt: time + 60_000 }));
    const session = createAuthSession({
      ...storage.tab(),
      now: () => time,
      store: createStore(),
      api: authApi({ refreshToken }),
      stopRealtime() {},
    });
    await session.actions.loadProfile();
    time = testTokens.accessExpiresAt;

    const expected = { userId: testProfile.id, accessToken: rotated.accessToken };
    await expect(Promise.all([session.dialogSession(), session.dialogSession()])).resolves.toEqual([expected, expected]);
    expect(refreshToken).toHaveBeenCalledExactlyOnceWith(testTokens.refreshToken);
  });

  it("restores a new tab with the current Bearer token and keeps view state per tab", async () => {
    const storage = sharedSession(ready());
    const getMe = vi.fn(async () => testProfile);
    const api = authApi({ getMe });
    const one = createApp({ socket, api, session: storage.tab() });
    const two = createApp({ socket, api, session: storage.tab() });
    one.start();
    two.start();
    await vi.waitFor(() => expect(two.store.getState().session).toBe("authenticated"));
    one.actions.selectChat("one");

    expect(getMe.mock.calls).toEqual([[testTokens.accessToken], [testTokens.accessToken]]);
    expect(two.store.getState().selectedChatId).toBeNull();
    expect(two.store.getState().profile).toEqual(testProfile);
    expect(JSON.stringify(two.store.getState())).not.toContain(testTokens.refreshToken);
    one.dispose();
    two.dispose();
  });

  it("reports an unavailable browser storage or lock without sending a refresh", async () => {
    const storage = sharedSession(ready(expiredAccess));
    const refreshToken = vi.fn(async () => rotated);
    const api = authApi({ refreshToken });
    const noStorage = storage.tab();
    vi.spyOn(noStorage.storage, "read").mockImplementation(() => { throw new Error("private browser data"); });
    const noLock = storage.tab();
    vi.spyOn(noLock.lock, "run").mockRejectedValue(new Error("private browser data"));

    for (const session of [noStorage, noLock]) {
      const app = createApp({ socket, api, session });
      await app.actions.loadProfile();
      expect(app.store.getState()).toMatchObject({ session: "anonymous", sessionNotice: "session_unavailable" });
      expect(JSON.stringify(app.store.getState())).not.toContain("private browser data");
    }
    expect(refreshToken).not.toHaveBeenCalled();
  });

  it("sends one refresh for two expired tabs and saves the pair before releasing the lock", async () => {
    const storage = sharedSession(ready(expiredAccess));
    const result = deferred<typeof rotated>();
    const refreshToken = vi.fn(() => result.promise);
    const getMe = vi.fn(async () => testProfile);
    const api = authApi({ refreshToken, getMe });
    const one = createApp({ socket, api, session: storage.tab() });
    const two = createApp({ socket, api, session: storage.tab() });
    one.start();
    two.start();

    await vi.waitFor(() => expect(refreshToken).toHaveBeenCalledExactlyOnceWith(testTokens.refreshToken));
    expect(storage.read()).toEqual({ state: "refreshing", sessionId: testTokens.sessionId });
    expect(getMe).not.toHaveBeenCalled();
    result.resolve(rotated);
    await vi.waitFor(() => {
      expect(one.store.getState().session).toBe("authenticated");
      expect(two.store.getState().session).toBe("authenticated");
    });
    expect(refreshToken).toHaveBeenCalledTimes(1);
    expect(getMe.mock.calls).toEqual([[rotated.accessToken], [rotated.accessToken]]);
    expect(storage.read()).toEqual(ready(rotated));
    one.dispose();
    two.dispose();
  });

  it.each(["lost response", "abandoned tab", "revoked", "expired"])("never resends a refresh after %s", async (outcome) => {
    const initial = outcome === "abandoned tab"
      ? { state: "refreshing" as const, sessionId: testTokens.sessionId }
      : ready({ ...expiredAccess, refreshExpiresAt: outcome === "expired" ? testTime : testTokens.refreshExpiresAt });
    const storage = sharedSession(initial);
    const refreshToken = vi.fn(async () => {
      throw new AuthError(outcome === "revoked" ? "unauthenticated" : "unavailable");
    });
    const api = authApi({ refreshToken });
    const one = createApp({ socket, api, session: storage.tab() });
    const two = createApp({ socket, api, session: storage.tab() });

    await Promise.all([one.actions.loadProfile(), two.actions.loadProfile()]);

    expect(refreshToken).toHaveBeenCalledTimes(outcome === "lost response" || outcome === "revoked" ? 1 : 0);
    expect(storage.read()).toBeNull();
    expect(one.store.getState()).toMatchObject({ session: "anonymous", sessionNotice: "session_expired" });
    expect(two.store.getState().session).toBe("anonymous");
  });

  it.each([false, true])("retries GetMe at most once after an unauthenticated response (%s)", async (stillUnauthorized) => {
    const storage = sharedSession(ready());
    const getMe = vi.fn(async (accessToken: string) => {
      if (accessToken === testTokens.accessToken || stillUnauthorized) {
        throw new AuthError("unauthenticated");
      }
      return testProfile;
    });
    const refreshToken = vi.fn(async () => rotated);
    const app = createApp({ socket, api: authApi({ getMe, refreshToken }), session: storage.tab() });

    await app.actions.loadProfile();

    expect(getMe.mock.calls).toEqual([[testTokens.accessToken], [rotated.accessToken]]);
    expect(refreshToken).toHaveBeenCalledExactlyOnceWith(testTokens.refreshToken);
    expect(app.store.getState().session).toBe(stillUnauthorized ? "anonymous" : "authenticated");
  });

  it("refreshes expired access under the lock, reports a transient logout failure and allows retry", async () => {
    const storage = sharedSession(ready());
    const tab = storage.tab();
    let time = testTime;
    const refreshToken = vi.fn(async () => ({ ...rotated, accessExpiresAt: time + 60_000 }));
    const logout = vi.fn(async () => {}).mockRejectedValueOnce(new AuthError("unavailable"));
    const app = createApp({ socket, api: authApi({ refreshToken, logout }), session: { ...tab, now: () => time } });
    await app.actions.loadProfile();
    time = testTokens.accessExpiresAt;

    await app.actions.logout();
    expect(refreshToken).toHaveBeenCalledExactlyOnceWith(testTokens.refreshToken);
    expect(logout).toHaveBeenCalledExactlyOnceWith(rotated.accessToken);
    expect(app.store.getState()).toMatchObject({ session: "authenticated", sessionNotice: "logout_failed", logoutPending: false });

    await app.actions.logout();
    expect(logout.mock.calls).toEqual([[rotated.accessToken], [rotated.accessToken]]);
    expect(app.store.getState().session).toBe("anonymous");
    expect(storage.read()).toBeNull();
  });

  it("waits for a sibling refresh, then logs out that session and clears both tabs", async () => {
    const storage = sharedSession(ready());
    let time = testTime;
    const refresh = deferred<typeof rotated>();
    const refreshToken = vi.fn(() => refresh.promise);
    const logout = vi.fn(async () => {});
    const api = authApi({ refreshToken, logout });
    const one = createApp({ socket, api, session: { ...storage.tab(), now: () => time } });
    const two = createApp({ socket, api, session: { ...storage.tab(), now: () => time } });
    one.start();
    two.start();
    await vi.waitFor(() => expect(two.store.getState().session).toBe("authenticated"));
    time = testTokens.accessExpiresAt;
    const loading = one.actions.loadProfile();
    await vi.waitFor(() => expect(refreshToken).toHaveBeenCalledTimes(1));
    const leaving = two.actions.logout();
    refresh.resolve({ ...rotated, accessExpiresAt: time + 60_000 });
    await Promise.all([loading, leaving]);

    await vi.waitFor(() => expect(one.store.getState().session).toBe("anonymous"));
    expect(two.store.getState().session).toBe("anonymous");
    expect(storage.read()).toBeNull();
    expect(logout).toHaveBeenCalledExactlyOnceWith(rotated.accessToken);
    one.dispose();
    two.dispose();
  });

  it("does not restore a late profile after logout or overwrite the next session", async () => {
    const storage = sharedSession(ready());
    const previousProfile = deferred<typeof testProfile>();
    const nextTokens = { ...testTokens, sessionId: "session-b", accessToken: "access-b" };
    const nextProfile = { id: "user-b", displayName: "Bob" };
    const getMe = vi.fn(async () => testProfile);
    const login = vi.fn(async () => nextTokens);
    const logout = vi.fn(async () => {});
    const api = authApi({ getMe, login, logout });
    const one = createApp({ socket, api, session: storage.tab() });
    const two = createApp({ socket, api, session: storage.tab() });
    one.start();
    two.start();
    await vi.waitFor(() => expect(two.store.getState().session).toBe("authenticated"));
    one.store.update({ selectedChatId: "old-chat", messages: { "old-chat": ["old-message"] } });
    getMe.mockImplementationOnce(() => previousProfile.promise).mockResolvedValue(nextProfile);
    const loading = one.actions.loadProfile();

    await two.actions.logout();
    await vi.waitFor(() => expect(one.store.getState()).toMatchObject({
      session: "anonymous", profile: null, selectedChatId: null, messages: {},
    }));
    await two.actions.login(credentials);
    previousProfile.resolve(testProfile);
    await loading;

    await vi.waitFor(() => expect(one.store.getState().profile).toEqual(nextProfile));
    expect(storage.read()).toEqual(ready(nextTokens));
    expect(logout).toHaveBeenCalledExactlyOnceWith(testTokens.accessToken);
    one.dispose();
    two.dispose();
  });
});
