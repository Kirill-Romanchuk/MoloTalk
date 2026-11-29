export interface ChatSummary {
  id: string;
  title: string;
  kind: "direct" | "group";
  lastMessageId?: string;
}

export interface Profile {
  id: string;
  displayName: string;
  username?: string;
}

export type ConnectionStatus = "closed" | "connecting" | "open" | "ready";
export type SessionStatus = "restoring" | "anonymous" | "authenticated";
export type SessionNotice = "session_expired" | "session_unavailable" | "logout_failed" | "logout_unconfirmed";

export type DialogRequestStatus = "idle" | "loading" | "ready" | "error" | "unauthenticated" | "not_found";

export interface AppState {
  connection: ConnectionStatus;
  session: SessionStatus;
  sessionNotice: SessionNotice | null;
  logoutPending: boolean;
  profile: Profile | null;
  chats: ChatSummary[];
  selectedChatId: string | null;
  dialogVersion: number;
  dialogList: { status: DialogRequestStatus; cursor?: string };
  dialogCard: { status: DialogRequestStatus; chat: ChatSummary | null };
  dialogSearch: { status: DialogRequestStatus; query: string; users: Profile[] };
  directChatStatus: DialogRequestStatus;
  messages: Record<string, string[]>;
  lastEventType: string | null;
  error: string | null;
}

export type Listener = () => void;

export interface Store {
  getState(): AppState;
  update(partial: Partial<AppState> | ((state: AppState) => Partial<AppState>)): void;
  subscribe(listener: Listener): () => void;
}

// Начальное состояние создаётся заново для каждого экземпляра: общих
// Изменяемые вложенные сущности копируются: переданный набор данных не должен
// становиться общим для двух экземпляров приложения.
function cloneState(state: AppState): AppState {
  return {
    ...state,
    profile: state.profile ? { ...state.profile } : null,
    chats: state.chats.map((chat) => ({ ...chat })),
    dialogList: { ...state.dialogList },
    dialogCard: { ...state.dialogCard, chat: state.dialogCard.chat ? { ...state.dialogCard.chat } : null },
    dialogSearch: { ...state.dialogSearch, users: state.dialogSearch.users.map((user) => ({ ...user })) },
    messages: Object.fromEntries(
      Object.entries(state.messages).map(([chatId, ids]) => [chatId, [...ids]]),
    ),
  };
}

// изменяемых коллекций между вкладками и тестами быть не должно.
export function createInitialState(overrides: Partial<AppState> = {}): AppState {
  return cloneState({
    connection: "closed",
    session: "restoring",
    sessionNotice: null,
    logoutPending: false,
    profile: null,
    chats: [],
    selectedChatId: null,
    dialogVersion: 0,
    dialogList: { status: "idle" },
    dialogCard: { status: "idle", chat: null },
    dialogSearch: { status: "idle", query: "", users: [] },
    directChatStatus: "idle",
    messages: {},
    lastEventType: null,
    error: null,
    ...overrides,
  });
}

export function createStore(initial: Partial<AppState> = {}): Store {
  let state = createInitialState(initial);
  const listeners = new Set<Listener>();

  return {
    getState: () => state,
    update(partial) {
      const next = typeof partial === "function" ? partial(state) : partial;
      state = { ...state, ...next };
      for (const listener of [...listeners]) {
        listener();
      }
    },
    subscribe(listener) {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
  };
}
