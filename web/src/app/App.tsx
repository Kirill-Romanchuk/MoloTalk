import { useEffect } from "react";
import { Navigate, NavLink, Outlet, Route, Routes, useParams } from "react-router-dom";

import { LoginScreen } from "../features/access/LoginScreen";
import { NotFoundScreen } from "../features/access/NotFoundScreen";
import { ProfileScreen } from "../features/access/ProfileScreen";
import { Composer } from "../features/composer/Composer";
import { DialogsScreen, UnreadCount } from "../features/dialogs/DialogsScreen";
import { GroupMembers } from "../features/dialogs/GroupControls";
import { Avatar } from "../features/access/Avatar";
import { Timeline } from "../features/timeline/Timeline";
import type { SessionNotice } from "../state/store";
import { useAppActions, useAppState, useDialogActions, useMessageActions } from "./AppProvider";

const sessionMessages: Record<SessionNotice, string> = {
  session_expired: "Сеанс завершён. Войдите снова.",
  session_unavailable: "Не удалось восстановить сеанс. Попробуйте ещё раз.",
  logout_failed: "Не удалось завершить сеанс. Попробуйте выйти ещё раз.",
  logout_unconfirmed: "Не удалось подтвердить завершение сеанса. Войдите снова.",
};

function AppLayout() {
  const { session, sessionNotice, logoutPending } = useAppState();
  const actions = useAppActions();
  return (
    <div className="app-shell">
      <header className="app-header">
        <strong>MoloTalk</strong>
        {session === "authenticated" ? (
          <nav aria-label="Основное меню">
            <NavLink to="/chats">Диалоги</NavLink>
            <NavLink to="/profile">Профиль</NavLink>
            <button type="button" disabled={logoutPending} onClick={() => void actions.logout()}>
              Выйти
            </button>
          </nav>
        ) : null}
      </header>
      <main className="app-main">
        {sessionNotice ? (
          <div className="session-notice">
            <p className="error" role="alert">{sessionMessages[sessionNotice]}</p>
            {sessionNotice === "session_unavailable" ? (
              <button type="button" onClick={() => void actions.loadProfile()}>Повторить</button>
            ) : null}
          </div>
        ) : null}
        <Outlet />
      </main>
    </div>
  );
}

function RequireSession() {
  const { session } = useAppState();
  if (session === "restoring") {
    return <p role="status">Восстанавливаем сеанс…</p>;
  }
  return session === "authenticated" ? <Outlet /> : <Navigate to="/login" replace />;
}

function LoginRoute() {
  const { session } = useAppState();
  if (session === "restoring") {
    return <p role="status">Восстанавливаем сеанс…</p>;
  }
  return session === "authenticated" ? <Navigate to="/chats" replace /> : <LoginScreen />;
}

function ChatScreen() {
  const { chatId } = useParams<{ chatId: string }>();
  const dialogActions = useDialogActions();
  const messageActions = useMessageActions();
  const { dialogCard, dialogVersion, unreadCounts } = useAppState();
  const selected = dialogCard.chat?.id === chatId ? dialogCard.chat : null;
  const selectedId = selected?.id;

  useEffect(() => {
    if (!chatId) return;
    void dialogActions.loadDialog(chatId);
    return () => dialogActions.closeDialog(chatId);
  }, [chatId, dialogActions, dialogVersion]);

  useEffect(() => {
    if (selectedId) return messageActions.open(selectedId);
  }, [selectedId, messageActions, dialogVersion]);

  return (
    <div className="chat-screen">
      <DialogsScreen />
      <section className="chat-content" aria-label="Открытый диалог">
        {selected ? (
          <>
            <h2>{selected.kind === "direct" && <Avatar id={selected.avatarAttachmentId} name={selected.title} />}
              {selected.title} <UnreadCount count={unreadCounts[selected.id] ?? selected.unreadCount} /></h2>
            {selected.kind === "group" && <GroupMembers key={selected.id} chat={selected} />}
            <Timeline chatId={selected.id} />
            <Composer chatId={selected.id} />
          </>
        ) : dialogCard.status === "not_found" ? (
          <p role="status">Диалог недоступен.</p>
        ) : dialogCard.status === "unauthenticated" ? (
          <p role="status">Войдите, чтобы открыть диалог.</p>
        ) : dialogCard.status === "error" ? (
          <>
            <p role="alert">Не удалось открыть диалог.</p>
            <button type="button" onClick={() => chatId && void dialogActions.loadDialog(chatId)}>Повторить открытие</button>
          </>
        ) : <p role="status">Загрузка диалога…</p>}
      </section>
    </div>
  );
}

export function AppRoutes() {
  return (
    <Routes>
      <Route element={<AppLayout />}>
        <Route path="/login" element={<LoginRoute />} />
        <Route element={<RequireSession />}>
          <Route path="/" element={<DialogsScreen />} />
          <Route path="/profile" element={<ProfileScreen />} />
          <Route path="/chats" element={<DialogsScreen />} />
          <Route path="/chats/:chatId" element={<ChatScreen />} />
        </Route>
        <Route path="*" element={<NotFoundScreen />} />
      </Route>
    </Routes>
  );
}
