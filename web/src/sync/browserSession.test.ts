import { afterEach, describe, expect, it, vi } from "vitest";

import { createBrowserSession } from "./browserSession";
import { ready } from "./test/authFixtures";

const key = "molotalk.auth.session.v1";

afterEach(() => window.localStorage.clear());

describe("browser session storage", () => {
  it("writes one record and removes it on logout", () => {
    const { storage } = createBrowserSession();
    storage.write(ready());
    expect(window.localStorage.length).toBe(1);
    expect(storage.read()).toEqual(ready());
    storage.write(null);
    expect(storage.read()).toBeNull();
    expect(window.localStorage.length).toBe(0);
  });

  it.each(["not-json", "null", '{"state":"ready","sessionId":"incomplete"}'])(
    "ignores a corrupt session record", (raw) => {
      window.localStorage.setItem(key, raw);
      expect(createBrowserSession().storage.read()).toBeNull();
    },
  );

  it("signals changes to the session key or storage clear and unsubscribes", () => {
    const listener = vi.fn();
    const unsubscribe = createBrowserSession().storage.subscribe(listener);
    window.dispatchEvent(new StorageEvent("storage", { key: "other", newValue: "value" }));
    window.dispatchEvent(new StorageEvent("storage", { key, newValue: "value" }));
    window.dispatchEvent(new StorageEvent("storage", { key: null }));
    unsubscribe();
    window.dispatchEvent(new StorageEvent("storage", { key, newValue: "another value" }));
    expect(listener.mock.calls).toEqual([[], []]);
  });
});
