import { createConnectTransport } from "@connectrpc/connect-web";

import { createStore, type AppState, type Store } from "../state/store";
import { createActions, type AppActions } from "../sync/actions";
import { createAuthSession } from "../sync/authSession";
import { createBrowserSession, type SessionEnvironment } from "../sync/browserSession";
import { createConnectApi } from "../sync/connectApi";
import { createDialogActions, type DialogActions } from "../sync/dialogActions";
import { createDialogApi } from "../sync/dialogApi";
import { createGatewaySocket } from "../sync/gatewaySocket";
import type { ApiPort, DialogApi, DialogSession, SocketPort } from "../sync/ports";

export interface AppInstance {
  store: Store;
  actions: AppActions;
  dialogActions: DialogActions;
  start(): void;
  dispose(): void;
}

export interface CreateAppOptions {
  api?: ApiPort;
  dialogApi?: DialogApi;
  socket?: SocketPort;
  initial?: Partial<AppState>;
  session?: SessionEnvironment;
}

// Точка сборки: создаёт независимый экземпляр приложения. В тестах сюда
// передаются подстановки, в браузере — производственные адаптеры.
export function createApp(options: CreateAppOptions = {}): AppInstance {
  const store = createStore(options.initial);
  const transport = options.api && options.dialogApi
    ? undefined
    : createConnectTransport({ baseUrl: window.location.origin });
  const api = options.api ?? createConnectApi({ transport });
  const socket = options.socket ?? createGatewaySocket();
  const realtime = createActions({ store, socket });
  const dialogApi = options.dialogApi ?? createDialogApi({
    transport,
    session: (): Promise<DialogSession | null> => session.dialogSession(),
  });
  const dialogActions = createDialogActions(store, dialogApi);
  const session = createAuthSession({
    ...(options.session ?? createBrowserSession()),
    api,
    store,
    stopRealtime: realtime.stopRealtime,
    clearDialogs: dialogActions.resetDialogs,
  });

  return {
    store,
    actions: { ...realtime, ...session.actions },
    dialogActions,
    start: session.start,
    dispose() {
      session.stop();
      realtime.stopRealtime();
    },
  };
}
