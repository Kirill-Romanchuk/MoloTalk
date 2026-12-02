import { useEffect } from "react";
import { Link, useNavigate } from "react-router-dom";

import { useAppActions, useAppState, useDialogActions } from "../../app/AppProvider";
import { PresenceLabel } from "./PresenceLabel";
import { CreateGroup } from "./GroupControls";
import { Avatar } from "../access/Avatar";

export function DialogsScreen() {
  const { chats, selectedChatId, dialogList, dialogSearch, directChatStatus, dialogVersion, unreadCounts, presence } = useAppState();
  const actions = useAppActions();
  const dialogActions = useDialogActions();
  const navigate = useNavigate();

  useEffect(() => {
    const stop = dialogActions.observeDialogs();
    void dialogActions.loadDialogs();
    return stop;
  }, [dialogActions, dialogVersion]);

  async function openDirectChat(peerId: string) {
    const chatId = await dialogActions.openDirectChat(peerId);
    if (chatId) navigate(`/chats/${chatId}`);
  }

  const signedOut = dialogList.status === "unauthenticated";
  return (
    <section className="dialogs" aria-label="Диалоги">
      <h2>Диалоги</h2>
      {signedOut ? <p role="status">Войдите, чтобы увидеть диалоги.</p> : (
        <>
          <CreateGroup />
          <label className="dialog-search">
            Найти собеседника
            <input
              type="search"
              maxLength={100}
              value={dialogSearch.query}
              onChange={(event) => void dialogActions.searchDialogUsers(event.target.value)}
            />
          </label>
          {dialogSearch.status === "loading" && <p role="status">Поиск…</p>}
          {dialogSearch.status === "ready" && dialogSearch.users.length === 0 && <p>Никого не нашли.</p>}
          {dialogSearch.status === "error" && (
            <p role="alert">
              Не удалось найти пользователей.{" "}
              <button type="button" onClick={() => void dialogActions.searchDialogUsers(dialogSearch.query)}>Повторить поиск</button>
            </p>
          )}
          {dialogSearch.status === "unauthenticated" && <p role="status">Войдите, чтобы искать собеседника.</p>}
          {dialogSearch.users.length > 0 && (
            <ul aria-label="Результаты поиска">
              {dialogSearch.users.map((user) => (
                <li key={user.id}>
                  <button
                    type="button"
                    disabled={directChatStatus === "loading"}
                    onClick={() => void openDirectChat(user.id)}
                  >
                    <Avatar id={user.avatarAttachmentId} name={user.displayName} />
                    {user.displayName}{user.username ? ` (@${user.username})` : ""}
                  </button>
                </li>
              ))}
            </ul>
          )}
          {(directChatStatus === "error" || directChatStatus === "not_found") && (
            <p role="alert">Не удалось создать диалог. Выбери собеседника ещё раз.</p>
          )}
          {directChatStatus === "unauthenticated" && <p role="status">Войдите, чтобы создать диалог.</p>}
          {dialogList.status === "loading" && <p role="status">Загрузка списка…</p>}
          {dialogList.status === "error" && (
            <p role="alert">
              Не удалось загрузить диалоги.{" "}
              <button type="button" onClick={() => void dialogActions.loadDialogs(Boolean(dialogList.cursor))}>
                Повторить загрузку
              </button>
            </p>
          )}
          {dialogList.status === "ready" && chats.length === 0 && <p>Диалогов пока нет.</p>}
          {chats.length > 0 && (
            <ul aria-label="Список диалогов">
              {chats.map((chat) => (
                <li key={chat.id} className={chat.id === selectedChatId ? "selected" : undefined}>
                  <Link to={`/chats/${chat.id}`} onClick={() => actions.selectChat(chat.id)} aria-current={chat.id === selectedChatId ? "page" : undefined}>
                    {chat.kind === "direct" && <Avatar id={chat.avatarAttachmentId} name={chat.title} />}
                    {chat.title}
                  </Link>
                  {chat.peerId && <PresenceLabel status={presence[chat.peerId]} />}
                  <UnreadCount count={unreadCounts[chat.id] ?? chat.unreadCount} />
                </li>
              ))}
            </ul>
          )}
          {dialogList.cursor && dialogList.status !== "error" && (
            <button type="button" disabled={dialogList.status === "loading"} onClick={() => void dialogActions.loadDialogs(true)}>
              Загрузить ещё
            </button>
          )}
        </>
      )}
    </section>
  );
}


export function UnreadCount({ count = 0 }: { count?: number }) {
  return count > 0 ? <span className="unread-count" aria-label={`Непрочитанные сообщения: ${count}`}>{count}</span> : null;
}
