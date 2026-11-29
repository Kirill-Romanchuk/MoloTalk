import { createConnectApi } from "../sync/connectApi";
import { createGatewaySocket } from "../sync/gatewaySocket";
import { createActions, type AppActions } from "../sync/actions";
import { createAuthSession } from "../sync/authSession";
import { createBrowserSession, type SessionEnvironment } from "../sync/browserSession";
import type { ApiPort, SocketPort } from "../sync/ports";
import { createStore, type AppState, type Store } from "../state/store";

export interface AppInstance {
  store: Store;
  actions: AppActions;
  start(): void;
  dispose(): void;
}

export interface CreateAppOptions {
  api?: ApiPort;
  socket?: SocketPort;
  initial?: Partial<AppState>;
  session?: SessionEnvironment;
}

// Точка сборки: создаёт независимый экземпляр приложения. В тестах сюда
// передаются подстановки, в браузере — производственные адаптеры.
export function createApp(options: CreateAppOptions = {}): AppInstance {
  const store = createStore(options.initial);
  const api = options.api ?? createConnectApi();
  const socket = options.socket ?? createGatewaySocket();
  const realtime = createActions({ store, socket });
  const session = createAuthSession({
    ...(options.session ?? createBrowserSession()),
    api,
    store,
    stopRealtime: realtime.stopRealtime,
  });

  return {
    store,
    actions: { ...realtime, ...session.actions },
    start: session.start,
    dispose() {
      session.stop();
      realtime.stopRealtime();
    },
  };
}
