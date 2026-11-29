import type { SessionActions } from "./authSession";
import type { SocketPort } from "./ports";
import type { Store } from "../state/store";

interface RealtimeActions {
  selectChat(chatId: string): void;
  startRealtime(): void;
  stopRealtime(): void;
}

export type AppActions = RealtimeActions & SessionActions;

export interface ActionDeps {
  store: Store;
  socket: SocketPort;
}

export function createActions({ store, socket }: ActionDeps): RealtimeActions {
  let unsubscribe: (() => void) | null = null;

  return {
    selectChat(chatId) {
      store.update({ selectedChatId: chatId });
    },

    startRealtime() {
      if (unsubscribe) {
        return;
      }
      store.update({ connection: "connecting" });
      unsubscribe = socket.connect({
        onOpen() {
          store.update({ connection: "open" });
        },
        onFrame(frame) {
          if (frame.case === "ready") {
            store.update({ connection: "ready" });
            return;
          }
          if (frame.case === "serverEvent") {
            store.update({ lastEventType: frame.value.event.case ?? null });
          }
          // HeartbeatAck пока не наблюдаем в состоянии: таймеры вне карточки.
        },
        onClose() {
          store.update({ connection: "closed" });
        },
        onError() {
          store.update({ error: "socket_error" });
        },
      });
    },

    stopRealtime() {
      unsubscribe?.();
      unsubscribe = null;
      store.update({ connection: "closed" });
    },
  };
}
