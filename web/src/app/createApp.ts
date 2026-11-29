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
import { createMessageApi } from "../sync/messageApi";
import type { ApiPort, DialogApi, DialogSession, GatewaySession, MessageApi, SocketPort } from "../sync/ports";

export interface AppInstance {
  store: Store;
  actions: AppActions;
  dialogActions: DialogActions;
  messageActions: MessageActions;
  start(): void;
  dispose(): void;
}

export interface CreateAppOptions {
  api?: ApiPort;
  dialogApi?: DialogApi;
  messageApi?: MessageApi;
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
  const messages = options.messageApi ?? createMessageApi(
    transport, (): Promise<DialogSession | null> => session.dialogSession(),
  );
  const messageActions = createMessageActions(store, messages);
  const realtime = createActions({
    store,
    socket,
    now: environment.now,
    session: (rejectedAccess): Promise<GatewaySession | null> => session.gatewaySession(rejectedAccess),
    revoke: (id): Promise<void> => session.revokeGatewaySession(id),
    event: messageActions.event,
    reconcile: (history) => {
      if (history) void messageActions.refresh();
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
    startRealtime: realtime.startRealtime,
    clearDialogs: () => {
      messageActions.reset();
      dialogActions.resetDialogs();
    },
  });

  return {
    store,
    actions: { ...realtime, ...session.actions },
    dialogActions,
    messageActions,
    start: session.start,
    dispose() {
      session.stop();
      messageActions.close();
      realtime.stopRealtime();
    },
  };
}
