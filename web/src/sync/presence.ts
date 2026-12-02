import { createClient, type Transport } from "@connectrpc/connect";
import { PresenceService } from "@api/molotalk/v1/presence_pb";
import { PresenceStatus } from "@api/molotalk/v1/types_pb";
import type { VisiblePresence, Store } from "../state/store";
import type { DialogSession } from "./ports";

export type ReadPresence = (ids: string[]) => Promise<Record<string, VisiblePresence>>;

export function presenceReader(transport: Transport, session: () => Promise<DialogSession | null>): ReadPresence {
  const client = createClient(PresenceService, transport);
  return async (ids) => {
    const current = await session();
    if (!current) return {};
    const values: Record<string, VisiblePresence> = {};
    for (let offset = 0; offset < ids.length; offset += 200) {
      const response = await client.getPresence({ userIds: ids.slice(offset, offset + 200) }, {
        headers: { Authorization: "Bearer " + current.accessToken }, timeoutMs: 3_000,
      });
      for (const entry of response.presences) {
        if (entry.status === PresenceStatus.ONLINE) values[entry.userId] = "online";
        if (entry.status === PresenceStatus.OFFLINE) values[entry.userId] = "offline";
      }
    }
    return values;
  };
}

export function createPresence(store: Store, read: ReadPresence, visible = () => !document.hidden) {
  let active = false;
  let signature = "";
  let generation = 0;
  let queued = false;
  let running = false;

  function subjects() {
    const state = store.getState();
    const selected = state.dialogCard.chat;
    const userId = state.profile?.id;
    if (!active || state.session !== "authenticated" || state.logoutPending || !userId) return { userId: "", ids: [] };
    const chats = selected ? [...state.chats, selected] : state.chats;
    const ids = new Set<string>();
    for (const chat of chats) {
      if (chat.kind === "direct" && chat.peerId) ids.add(chat.peerId);
      if (chat.id === selected?.id) for (const member of chat.members ?? []) ids.add(member.id);
    }
    ids.delete(userId);
    return { userId, ids: [...ids].sort() };
  }

  function refresh() {
    if (!active || !visible()) return;
    queued = true;
    if (!running) void run();
  }

  async function run() {
    running = true;
    try {
      while (queued && active && visible()) {
        queued = false;
        const { ids } = subjects();
        if (!ids.length) break;
        const request = generation;
        let result: Record<string, VisiblePresence> = {};
        try {
          result = await read(ids);
        } catch {
          // A failed snapshot cannot substantiate a previous ONLINE.
        }
        if (request !== generation || !active) continue;
        store.update({ presence: Object.fromEntries(ids.flatMap((id) => {
          const status = result[id];
          return status ? [[id, status]] : [];
        })) });
      }
    } finally {
      running = false;
    }
  }

  function reset() {
    generation++;
    queued = false;
    if (Object.keys(store.getState().presence).length > 0) store.update({ presence: {} });
  }

  function sync() {
    const { userId, ids } = subjects();
    const next = userId + ":" + ids.join(",");
    if (next === signature) return;
    signature = next;
    reset();
    refresh();
  }

  return {
    start() { active = true; sync(); },
    stop() { active = false; signature = ""; reset(); },
    reset() { signature = ""; reset(); },
    sync,
    refresh,
    event(id: string) {
      if (subjects().ids.includes(id)) {
        generation++;
        refresh();
      }
    },
  };
}
