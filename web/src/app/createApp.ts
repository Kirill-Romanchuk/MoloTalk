import { createConnectTransport } from "@connectrpc/connect-web";

import { createStore, type AppState, type Store } from "../state/store";
import { createActions, type AppActions } from "../sync/actions";
import { createAuthSession } from "../sync/authSession";
import { createAvatarActions, type AvatarActions } from "../sync/avatarActions";
import { createAvatarApi, createMessageFileApi, type AvatarApi, type MessageFileApi } from "../sync/avatarApi";
import { createBrowserSession, type SessionEnvironment } from "../sync/browserSession";
import { createConnectApi } from "../sync/connectApi";
import { createDialogActions, type DialogActions } from "../sync/dialogActions";
import { createDialogApi } from "../sync/dialogApi";
import { createGatewaySocket } from "../sync/gatewaySocket";
import { createMessageActions, type MessageActions } from "../sync/messageActions";
import { createMessageApi, messageFromWire } from "../sync/messageApi";
import { createPresence, presenceReader, type ReadPresence } from "../sync/presence";
import { createReceiptActions, type ReceiptActions } from "../sync/receiptActions";
import type { ApiPort, DialogApi, DialogSession, GatewaySession, GroupApi, MessageApi, ReceiptApi, SocketPort } from "../sync/ports";

export interface AppInstance {
  store: Store;
  actions: AppActions;
  dialogActions: DialogActions;
  messageActions: MessageActions;
  receiptActions: ReceiptActions;
  avatarActions: AvatarActions;
  start(): void;
  dispose(): void;
}

export interface CreateAppOptions {
  api?: ApiPort;
  dialogApi?: DialogApi;
  groupApi?: GroupApi;
  messageApi?: MessageApi;
  receiptApi?: ReceiptApi;
  readPresence?: ReadPresence;
  avatarApi?: AvatarApi;
  messageFileApi?: MessageFileApi;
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
  const connectDialogs = createDialogApi({
    transport,
    session: (): Promise<DialogSession | null> => session.dialogSession(),
  });
  const chatApi = createMessageApi(
    transport, (): Promise<DialogSession | null> => session.dialogSession(),
  );
  const receipts = createReceiptActions(store, options.receiptApi ?? chatApi);
  const messageActions = createMessageActions(store, options.messageApi ?? chatApi, undefined, receipts.observe, {
    api: options.messageFileApi ?? createMessageFileApi(transport), session: () => session.dialogSession(), now: environment.now,
  });
  const dialogActions = createDialogActions(store, options.dialogApi ?? connectDialogs,
    options.groupApi ?? connectDialogs, messageActions.discard);
  const presence = createPresence(store, options.readPresence ?? presenceReader(transport, () => session.dialogSession()));
  let started = false;
  let observedProfile: object | undefined;
  let refresh = { pending: false, history: false, own: false, running: false };

  function reconcileProfiles(history: boolean, own: boolean) {
    if (!started || store.getState().session !== "authenticated" || store.getState().logoutPending) return;
    refresh.pending = true;
    refresh.history ||= history;
    refresh.own ||= own;
    if (!refresh.running) void runProfileRefresh(refresh);
  }

  async function runProfileRefresh(batch: typeof refresh) {
    batch.running = true;
    while (batch === refresh && batch.pending && store.getState().session === "authenticated" && !store.getState().logoutPending) {
      const { history, own } = batch;
      const observation = observedProfile;
      batch.pending = batch.history = batch.own = false;
      await Promise.allSettled([
        dialogActions.refreshDialogs(),
        history ? messageActions.refresh() : undefined,
        own && observation ? session.refreshProfile(undefined, () => observedProfile === observation) : undefined,
      ]);
    }
    batch.running = false;
  }

  const realtime = createActions({
    store,
    socket,
    now: environment.now,
    session: (rejectedAccess): Promise<GatewaySession | null> => session.gatewaySession(rejectedAccess),
    revoke: (id): Promise<void> => session.revokeGatewaySession(id),
    event(event) {
      const change = event.event;
      if (change.case === "membershipChanged" && change.value.userId === store.getState().profile?.id) {
        dialogActions.suspendMembership(change.value.chatId);
      } else {
        messageActions.event(event);
      }
      receipts.event(event);
      if (change.case === "presenceChanged") presence.event(change.value.userId);
      if (change.case === "profileChanged") {
        reconcileProfiles(true, change.value.id === store.getState().profile?.id);
      }
    },
    ready(states) { receipts.ready(states); presence.refresh(); },
    observeMessage: (message) => receipts.observeSummary(messageFromWire(message)),
    reconcile: (history) => {
      if (history) void receipts.refresh();
      reconcileProfiles(Boolean(history), Boolean(history));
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
      refresh = { pending: false, history: false, own: false, running: false };
      messageActions.reset();
      receipts.reset();
      presence.reset();
      dialogActions.resetDialogs();
      avatarActions.reset();
    },
  });
  const avatarActions = createAvatarActions(
    options.avatarApi ?? createAvatarApi(transport), session.gatewaySession, session.updateAvatar, environment.now,
  );

  const refreshVisible = () => {
    if (!document.hidden) {
      void receipts.refresh();
      presence.refresh();
      // The active history has its own visibility and interval handlers.
      reconcileProfiles(false, true);
    }
  };
  let refreshTimer: ReturnType<typeof setInterval> | undefined;
  let presenceTimer: ReturnType<typeof setInterval> | undefined;
  let unsubscribePresence: (() => void) | undefined;

  return {
    store,
    actions: {
      ...realtime,
      ...session.actions,
      observeProfile() {
        const observation = {};
        observedProfile = observation;
        reconcileProfiles(false, true);
        return () => { if (observedProfile === observation) observedProfile = undefined; };
      },
    },
    dialogActions,
    messageActions,
    receiptActions: receipts,
    avatarActions,
    start() {
      started = true;
      unsubscribePresence ??= store.subscribe(presence.sync);
      presence.start();
      presenceTimer ??= setInterval(presence.refresh, 6_000);
      session.start();
      document.addEventListener("visibilitychange", refreshVisible);
      refreshTimer ??= setInterval(refreshVisible, 30_000);
    },
    dispose() {
      started = false;
      refresh = { pending: false, history: false, own: false, running: false };
      document.removeEventListener("visibilitychange", refreshVisible);
      clearInterval(refreshTimer);
      refreshTimer = undefined;
      clearInterval(presenceTimer);
      presenceTimer = undefined;
      unsubscribePresence?.();
      unsubscribePresence = undefined;
      presence.stop();
      session.stop();
      receipts.reset();
      avatarActions.reset();
      messageActions.close();
      dialogActions.resetDialogs();
      realtime.stopRealtime();
    },
  };
}
