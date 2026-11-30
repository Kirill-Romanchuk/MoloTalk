import { createConnectTransport } from "@connectrpc/connect-web";

import { createStore, type AppState, type Store } from "../state/store";
import { createActions, type AppActions } from "../sync/actions";
import { createAuthSession } from "../sync/authSession";
import { createBrowserSession, type SessionEnvironment } from "../sync/browserSession";
import { createConnectApi } from "../sync/connectApi";
import { createDialogActions, type DialogActions } from "../sync/dialogActions";
import { createDialogApi } from "../sync/dialogApi";
import { createGatewaySocket } from "../sync/gatewaySocket";
import { createMessageActions, type MessageActions } from "../sync/messageActions";
import { createMessageApi, messageFromWire } from "../sync/messageApi";
import { createReceiptActions, type ReceiptActions } from "../sync/receiptActions";
import type { ApiPort, DialogApi, DialogSession, GatewaySession, MessageApi, ReceiptApi, SocketPort } from "../sync/ports";

export interface AppInstance {
  store: Store;
  actions: AppActions;
  dialogActions: DialogActions;
  messageActions: MessageActions;
  receiptActions: ReceiptActions;
  start(): void;
  dispose(): void;
}

export interface CreateAppOptions {
  api?: ApiPort;
  dialogApi?: DialogApi;
  messageApi?: MessageApi;
  receiptApi?: ReceiptApi;
  socket?: SocketPort;
  initial?: Partial<AppState>;
  session?: SessionEnvironment;
}

// Точка сборки: создаёт независимый экземпляр приложения. В тестах сюда
// передаются подстановки, в браузере — производственные адаптеры.
export function createApp(options: CreateAppOptions = {}): AppInstance {
  const store = createStore(options.initial);
  const transport = createConnectTransport({ baseUrl: window.location.origin });
  const api = options.api ?? createConnectApi({ transport });
  const socket = options.socket ?? createGatewaySocket();
  const environment = options.session ?? createBrowserSession();
  const dialogApi = options.dialogApi ?? createDialogApi({
    transport,
    session: (): Promise<DialogSession | null> => session.dialogSession(),
  });
  const dialogActions = createDialogActions(store, dialogApi);
  const chatApi = createMessageApi(
    transport, (): Promise<DialogSession | null> => session.dialogSession(),
  );
  const receipts = createReceiptActions(store, options.receiptApi ?? chatApi);
  const messageActions = createMessageActions(store, options.messageApi ?? chatApi, undefined, receipts.observe);
  const realtime = createActions({
    store,
    socket,
    now: environment.now,
    session: (rejectedAccess): Promise<GatewaySession | null> => session.gatewaySession(rejectedAccess),
    revoke: (id): Promise<void> => session.revokeGatewaySession(id),
    event(event) {
      messageActions.event(event);
      receipts.event(event);
    },
    ready: receipts.ready,
    observeMessage: (message) => receipts.observeSummary(messageFromWire(message)),
    reconcile: (history) => {
      if (history) {
        void messageActions.refresh();
        void receipts.refresh();
      }
      void dialogActions.loadDialogs();
      const { selectedChatId } = store.getState();
      if (selectedChatId) void dialogActions.loadDialog(selectedChatId);
    },
  });
  const session = createAuthSession({
    ...environment,
    api,
    store,
    stopRealtime: realtime.stopRealtime,
    startRealtime() {
      realtime.startRealtime();
      void receipts.refresh();
    },
    clearDialogs: () => {
      messageActions.reset();
      receipts.reset();
      dialogActions.resetDialogs();
    },
  });

  const refreshVisible = () => {
    if (!document.hidden) void receipts.refresh();
  };
  let refreshTimer: ReturnType<typeof setInterval> | undefined;

  return {
    store,
    actions: { ...realtime, ...session.actions },
    dialogActions,
    messageActions,
    receiptActions: receipts,
    start() {
      session.start();
      document.addEventListener("visibilitychange", refreshVisible);
      refreshTimer ??= setInterval(refreshVisible, 30_000);
    },
    dispose() {
      document.removeEventListener("visibilitychange", refreshVisible);
      clearInterval(refreshTimer);
      refreshTimer = undefined;
      session.stop();
      receipts.reset();
      messageActions.close();
      realtime.stopRealtime();
    },
  };
}
