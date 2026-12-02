export type VisiblePresence = "online" | "offline";

export interface ChatSummary {
  peerId?: string;
  id: string;
  title: string;
  kind: "direct" | "group";
  lastMessageId?: string;
  unreadCount?: number;
  avatarAttachmentId?: string;
  members?: GroupMember[];
}

export interface GroupMember {
  id: string;
  displayName: string;
  username?: string;
  avatarAttachmentId?: string;
  role: "owner" | "admin" | "member";
}

export interface Profile {
  id: string;
  displayName: string;
  username?: string;
  avatarAttachmentId?: string;
}

export type ConnectionStatus = "closed" | "connecting" | "open" | "ready";
export type SessionStatus = "restoring" | "anonymous" | "authenticated";
export type SessionNotice = "session_expired" | "session_unavailable" | "logout_failed" | "logout_unconfirmed";

export type DialogRequestStatus = "idle" | "loading" | "ready" | "error" | "unauthenticated" | "not_found";

export interface ReceiptSummary {
  recipients: number;
  delivered: number;
  read: number;
}

export interface ChatMessage {
  id: string;
  chatId: string;
  clientId: string;
  authorId: string;
  authorName: string;
  authorAvatarId?: string;
  text?: string;
  revision: number;
  deleted: boolean;
  createdAt: number;
  editedAt?: number;
  receiptSummary?: ReceiptSummary;
  attachments?: MessageAttachment[];
  attachmentsLinked?: boolean;
}

export interface MessageAttachment {
  id: string;
  filename: string;
  contentType: string;
  sizeBytes: number;
  hasThumbnail: boolean;
}

export interface DraftFile {
  key: string;
  name: string;
  status: "uploading" | "ready" | "failed";
  attachmentId?: string;
}

export interface MessageDraft {
  text: string;
  pending?: { id: string; status: "sending" | "failed" };
  files?: DraftFile[];
  fileError?: "format" | "size" | "count";
}

export interface MessageHistory {
  chatId: string | null;
  items: ChatMessage[];
  status: "loading" | "ready" | "error" | "unavailable";
  hasEarlier: boolean;
  paging: boolean;
}

export function emptyHistory(chatId: string | null = null): MessageHistory {
  return { chatId, items: [], status: "loading", hasEarlier: false, paging: false };
}

export interface AppState {
  connection: ConnectionStatus;
  session: SessionStatus;
  sessionNotice: SessionNotice | null;
  logoutPending: boolean;
  profile: Profile | null;
  chats: ChatSummary[];
  presence: Record<string, VisiblePresence>;
  selectedChatId: string | null;
  dialogVersion: number;
  dialogList: { status: DialogRequestStatus; cursor?: string };
  dialogCard: { status: DialogRequestStatus; chat: ChatSummary | null };
  dialogSearch: { status: DialogRequestStatus; query: string; users: Profile[] };
  directChatStatus: DialogRequestStatus;
  messages: Record<string, string[]>;
  history: MessageHistory;
  drafts: Record<string, MessageDraft>;
  receiptSummaries: Record<string, ReceiptSummary>;
  unreadCounts: Record<string, number>;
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
  function cloneChat(chat: ChatSummary): ChatSummary {
    return chat.members ? { ...chat, members: chat.members.map((member) => ({ ...member })) } : { ...chat };
  }
  return {
    ...state,
    profile: state.profile ? { ...state.profile } : null,
    chats: state.chats.map(cloneChat),
    presence: { ...state.presence },
    dialogList: { ...state.dialogList },
    dialogCard: { ...state.dialogCard, chat: state.dialogCard.chat ? cloneChat(state.dialogCard.chat) : null },
    dialogSearch: { ...state.dialogSearch, users: state.dialogSearch.users.map((user) => ({ ...user })) },
    history: { ...state.history, items: state.history.items.map((item) => ({
      ...item, attachments: item.attachments?.map((file) => ({ ...file })),
    })) },
    receiptSummaries: { ...state.receiptSummaries },
    unreadCounts: { ...state.unreadCounts },
    drafts: Object.fromEntries(Object.entries(state.drafts).map(([id, draft]) => [
      id, { ...draft, pending: draft.pending ? { ...draft.pending } : undefined,
        files: draft.files?.map((file) => ({ ...file })) },
    ])),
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
    presence: {},
    selectedChatId: null,
    dialogVersion: 0,
    dialogList: { status: "idle" },
    dialogCard: { status: "idle", chat: null },
    dialogSearch: { status: "idle", query: "", users: [] },
    directChatStatus: "idle",
    messages: {},
    history: emptyHistory(),
    drafts: {},
    receiptSummaries: {},
    unreadCounts: {},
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
