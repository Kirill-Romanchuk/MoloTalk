import { Code, ConnectError } from "@connectrpc/connect";
import { expect, it, vi } from "vitest";

import { createAvatarActions, type AvatarDraft } from "./avatarActions";
import type { AvatarApi } from "./avatarApi";
import { deferred } from "./test/authFixtures";

const current = { id: "session", userId: "owner", accessToken: "test-access", expiresAt: 50_000 };
const ticket = { id: "avatar", url: "https://objects.example.test", expiresAt: 10_000, contentType: "image/png" };

function testApi(overrides: Partial<AvatarApi> = {}): AvatarApi {
  return {
    prepare: vi.fn().mockResolvedValue(ticket),
    put: vi.fn().mockResolvedValue(undefined),
    complete: vi.fn().mockResolvedValue(undefined),
    thumbnail: vi.fn(),
    ...overrides,
  };
}

it("retries a failed PUT and preserves a READY id for a failed profile write", async () => {
  const put = vi.fn().mockRejectedValueOnce(new ConnectError("failed", Code.Unavailable)).mockResolvedValue(undefined);
  const api = testApi({ put });
  const save = vi.fn().mockRejectedValueOnce(new Error("offline")).mockResolvedValue(undefined);
  const actions = createAvatarActions(api, async () => current, save, () => 1);
  const draft: AvatarDraft = { file: new File(["test"], "avatar.png", { type: "image/png" }) };
  const signal = new AbortController().signal;
  await expect(actions.upload(draft, signal)).rejects.toMatchObject({ code: Code.Unavailable });
  await expect(actions.upload(draft, signal)).rejects.toThrow("offline");
  await actions.upload(draft, signal);
  expect(api.prepare).toHaveBeenCalledTimes(1);
  expect(put).toHaveBeenCalledTimes(2);
  expect(api.complete).toHaveBeenCalledTimes(1);
  expect(save.mock.calls.map(([id, sessionId]) => [id, sessionId])).toEqual([["avatar", "session"], ["avatar", "session"]]);
});

it("rejects a stale upload before it can modify a new session", async () => {
  const put = deferred<void>();
  const sending = vi.fn(() => put.promise);
  const api = testApi({ put: sending });
  const save = vi.fn();
  let session = current;
  const actions = createAvatarActions(api, async () => session, save, () => 1);
  const draft: AvatarDraft = { file: new File(["test"], "avatar.png") };
  const upload = actions.upload(draft, new AbortController().signal);
  await vi.waitFor(() => expect(sending).toHaveBeenCalledTimes(1));
  session = { ...current, id: "different" };
  put.resolve();
  await expect(upload).rejects.toMatchObject({ reason: "unauthenticated" });
  expect(api.complete).not.toHaveBeenCalled();
  expect(save).not.toHaveBeenCalled();
});

it("gets a new PUT URL after the original ticket expires", async () => {
  const prepare = vi.fn().mockResolvedValueOnce(ticket).mockResolvedValue({ ...ticket, id: "renewed", expiresAt: 20_000 });
  const put = vi.fn().mockRejectedValueOnce(new Error("offline")).mockResolvedValue(undefined);
  const api = testApi({ prepare, put });
  const save = vi.fn();
  let now = 1;
  const actions = createAvatarActions(api, async () => current, save, () => now);
  const draft: AvatarDraft = { file: new File(["test"], "avatar.png") };
  await expect(actions.upload(draft, new AbortController().signal)).rejects.toThrow("offline");
  now = ticket.expiresAt;
  await actions.upload(draft, new AbortController().signal);
  expect(prepare).toHaveBeenCalledTimes(2);
  expect(save).toHaveBeenCalledWith("renewed", "session", expect.any(AbortSignal));
});

it("shares an image fetch between views and releases the Blob URL on session reset", async () => {
  const preview = deferred<Blob>();
  const api = testApi({ thumbnail: vi.fn(() => preview.promise) });
  const create = vi.fn(() => "blob:avatar");
  const revoke = vi.fn();
  const originalCreate = URL.createObjectURL;
  const originalRevoke = URL.revokeObjectURL;
  URL.createObjectURL = create;
  URL.revokeObjectURL = revoke;
  try {
    const actions = createAvatarActions(api, async () => current, vi.fn(), () => 1);
    const first = vi.fn();
    const second = vi.fn();
    const stop = actions.watch("avatar", first);
    actions.watch("avatar", second);
    preview.resolve(new Blob(["test"]));
    await vi.waitFor(() => expect(first).toHaveBeenLastCalledWith("blob:avatar"));
    expect(second).toHaveBeenLastCalledWith("blob:avatar");
    expect(api.thumbnail).toHaveBeenCalledTimes(1);
    stop();
    expect(revoke).not.toHaveBeenCalled();
    actions.reset();
    expect(revoke).toHaveBeenCalledExactlyOnceWith("blob:avatar");
    expect(second).toHaveBeenLastCalledWith(null);
  } finally {
    URL.createObjectURL = originalCreate;
    URL.revokeObjectURL = originalRevoke;
  }
});
