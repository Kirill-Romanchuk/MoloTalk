import { describe, expect, it, vi } from "vitest";
import { createStore } from "../state/store";
import { createPresence } from "./presence";

function fixture() {
  return createStore({
    session: "authenticated", profile: { id: "viewer", displayName: "Viewer" },
    chats: [{ id: "chat", kind: "direct", title: "Peer", peerId: "peer" }],
  });
}

describe("presence reconciliation", () => {
  it("does not read while hidden and clears an unverifiable snapshot", async () => {
    const store = fixture();
    let visible = false;
    const reader = vi.fn().mockResolvedValueOnce({ peer: "online" }).mockRejectedValueOnce(new Error("Redis unavailable"));
    const presence = createPresence(store, reader, () => visible);
    presence.start();
    expect(reader).not.toHaveBeenCalled();
    visible = true;
    presence.refresh();
    await vi.waitFor(() => expect(store.getState().presence).toEqual({ peer: "online" }));
    presence.refresh();
    await vi.waitFor(() => expect(store.getState().presence).toEqual({}));
    presence.stop();
  });

  it("drops an in-flight result after visibility or session changes", async () => {
    const store = fixture();
    let respond!: (value: { peer: "online" }) => void;
    const reader = vi.fn(() => new Promise<{ peer: "online" }>((resolve) => { respond = resolve; }));
    const presence = createPresence(store, reader, () => true);
    const unsubscribe = store.subscribe(presence.sync);
    presence.start();
    store.update({ chats: [], profile: null, session: "anonymous" });
    respond({ peer: "online" });
    await Promise.resolve();
    expect(store.getState().presence).toEqual({});
    unsubscribe();
  });
});
