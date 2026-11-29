import { useEffect } from "react";
import { Navigate, NavLink, Outlet, Route, Routes, useParams } from "react-router-dom";

import { LoginScreen } from "../features/access/LoginScreen";
import { NotFoundScreen } from "../features/access/NotFoundScreen";
import { ProfileScreen } from "../features/access/ProfileScreen";
import { Composer } from "../features/composer/Composer";
import { DialogsScreen } from "../features/dialogs/DialogsScreen";
import { Timeline } from "../features/timeline/Timeline";
import type { SessionNotice } from "../state/store";
import { useAppActions, useAppState } from "./AppProvider";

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
  const actions = useAppActions();

  // Подписка живёт ровно столько, сколько открыт диалог.
  useEffect(() => {
    actions.startRealtime();
    return () => actions.stopRealtime();
  }, [actions]);

  return (
    <div className="chat-screen">
      <DialogsScreen />
      <section className="chat-content">
        <Timeline chatId={chatId ?? null} />
        <Composer chatId={chatId ?? null} />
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
