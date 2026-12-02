import { Code, ConnectError } from "@connectrpc/connect";
import type { AvatarApi, UploadTicket } from "./avatarApi";
import { AuthError } from "./authError";
import type { GatewaySession } from "./ports";

export const maxAvatarBytes = 5 * 1024 * 1024;
export interface AvatarDraft {
  file: File;
  sessionId?: string;
  ticket?: UploadTicket;
  uploaded?: boolean;
  ready?: boolean;
}

interface Thumbnail {
  abort: AbortController;
  url: string | null;
  listeners: Set<(url: string | null) => void>;
}

export function createAvatarActions(
  api: AvatarApi,
  session: () => Promise<GatewaySession | null>,
  save: (id: string | null, sessionId: string, signal: AbortSignal) => Promise<void>,
  now: () => number,
) {
  const thumbnails = new Map<string, Thumbnail>();
  let generation = new AbortController();

  async function active(expected?: string): Promise<GatewaySession> {
    const current = await session();
    if (!current || expected && current.id !== expected) throw new AuthError("unauthenticated");
    return current;
  }

  async function fetchThumbnail(id: string, entry: Thumbnail) {
    const signal = entry.abort.signal;
    for (let attempt = 0; attempt < 2; attempt += 1) {
      try {
        const owner = await active();
        const image = await api.thumbnail(owner.accessToken, id, signal);
        await active(owner.id);
        if (signal.aborted) return;
        entry.url = URL.createObjectURL(image);
        for (const notify of entry.listeners) notify(entry.url);
        return;
      } catch (error) {
        const code = ConnectError.from(error).code;
        if (signal.aborted || error instanceof AuthError || code === Code.NotFound || attempt === 1) return;
        await new Promise<void>((resolve) => setTimeout(resolve, 2_000));
        if (signal.aborted) return;
      }
    }
  }

  function release(entry: Thumbnail) {
    entry.abort.abort();
    if (entry.url) URL.revokeObjectURL(entry.url);
    for (const notify of entry.listeners) notify(null);
    entry.listeners.clear();
  }

  return {
    watch(id: string, notify: (url: string | null) => void) {
      let entry = thumbnails.get(id);
      if (!entry) {
        entry = { abort: new AbortController(), url: null, listeners: new Set() };
        thumbnails.set(id, entry);
        void fetchThumbnail(id, entry);
      }
      const observed = entry;
      observed.listeners.add(notify);
      notify(observed.url);
      return () => {
        observed.listeners.delete(notify);
        if (observed.listeners.size === 0 && thumbnails.get(id) === observed) {
          thumbnails.delete(id);
          release(observed);
        }
      };
    },
    reset() {
      generation.abort();
      generation = new AbortController();
      for (const entry of thumbnails.values()) release(entry);
      thumbnails.clear();
    },
    async upload(draft: AvatarDraft, request: AbortSignal) {
      const signal = AbortSignal.any([request, generation.signal]);
      const owner = await active(draft.sessionId);
      signal.throwIfAborted();
      draft.sessionId = owner.id;
      if (!draft.ready) {
        if (!draft.ticket || !draft.uploaded && draft.ticket.expiresAt <= now()) {
          draft.ticket = await api.prepare(owner.accessToken, draft.file, signal);
          draft.uploaded = false;
        }
        if (!draft.uploaded) {
          await api.put(draft.ticket, draft.file, signal);
          draft.uploaded = true;
        }
        const current = await active(owner.id);
        try {
          await api.complete(current.accessToken, draft.ticket.id, signal);
        } catch (error) {
          if (draft.ticket.expiresAt <= now() && ConnectError.from(error).code === Code.FailedPrecondition) {
            draft.ticket = undefined;
            draft.uploaded = false;
          }
          throw error;
        }
        draft.ready = true;
      }
      signal.throwIfAborted();
      await save(draft.ticket!.id, owner.id, signal);
    },
    async clear(request: AbortSignal) {
      const signal = AbortSignal.any([request, generation.signal]);
      const owner = await active();
      signal.throwIfAborted();
      await save(null, owner.id, signal);
    },
  };
}

export type AvatarActions = ReturnType<typeof createAvatarActions>;
