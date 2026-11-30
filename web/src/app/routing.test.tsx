import { Code, ConnectError } from "@connectrpc/connect";
import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";

import { AppRoutes } from "./App";
import { AppProvider } from "./AppProvider";
import { createApp, type CreateAppOptions } from "./createApp";
import type { DialogApi, MessageApi } from "../sync/ports";
import { AuthError } from "../sync/authError";
import { authApi, deferred, ready, sharedSession, testProfile, testTokens } from "../sync/test/authFixtures";

const chatId = "01ARZ3NDEKTSV4RRFFQ69G5FA4";

const dialogApi: DialogApi = {
  listChats: async () => ({ chats: [] }),
  getChat: async (id) => ({ id, title: "Bob", kind: "direct" }),
  searchUsers: async () => [],
  createDirectChat: async () => ({ id: chatId, title: "Bob", kind: "direct" }),
};

function Location() {
  return <output aria-label="Current path">{useLocation().pathname}</output>;
}

function renderAt(path: string, options: CreateAppOptions = {}) {
  const app = createApp({
    api: authApi(),
    socket: { connect: () => () => {} },
    session: sharedSession().tab(),
    dialogApi,
    messageApi: {
      read: async () => ({ messages: [] }),
      send: async () => { throw new Error("unexpected send"); },
      edit: async () => { throw new Error("unexpected edit"); },
      remove: async () => { throw new Error("unexpected remove"); },
    },
    ...options,
  });
  render(
    <AppProvider app={app}>
      <MemoryRouter initialEntries={[path]}>
        <AppRoutes />
        <Location />
      </MemoryRouter>
    </AppProvider>,
  );
  return app;
}

function enter(label: string, value: string) {
  fireEvent.change(screen.getByLabelText(label), { target: { value } });
}

afterEach(cleanup);

describe("routes", () => {
  it("edits a Unicode profile name, preserves a dirty field and blocks duplicate submissions", async () => {
    let remote = { ...testProfile, username: "alice" };
    const completion = deferred<typeof remote>();
    const updateProfile = vi.fn(() => completion.promise);
    const app = renderAt("/profile", {
      session: sharedSession(ready()).tab(),
      api: authApi({ updateProfile, getMe: async () => remote }),
    });
    const form = await screen.findByRole("form", { name: "Изменение имени" });
    const field = within(form).getByLabelText<HTMLInputElement>("Отображаемое имя");
    const button = within(form).getByRole<HTMLButtonElement>("button", { name: "Сохранить имя" });
    for (const value of ["", "\u2003\u00a0", "🙂".repeat(65)]) {
      fireEvent.change(field, { target: { value } });
      fireEvent.submit(form);
      const error = within(form).getByRole("alert");
      expect(field.getAttribute("aria-describedby")).toBe(error.id);
      expect(updateProfile).not.toHaveBeenCalled();
    }

    fireEvent.change(field, { target: { value: "Я" } });
    remote = { ...remote, displayName: "From another session" };
    await act(async () => app.actions.loadProfile());
    expect(field.value).toBe("Я");
    fireEvent.click(button);
    fireEvent.submit(form);
    await vi.waitFor(() => expect(updateProfile).toHaveBeenCalledExactlyOnceWith(testTokens.accessToken, "Я"));
    expect(button.disabled).toBe(true);
    await act(async () => completion.resolve(remote = { ...remote, displayName: "Я" }));
    expect(within(form).getByRole("status").textContent).toBe("Имя сохранено.");
    expect(app.store.getState().profile).toEqual(remote);

    updateProfile.mockResolvedValueOnce(remote = { ...remote, displayName: "🙂".repeat(64) });
    fireEvent.change(field, { target: { value: remote.displayName } });
    fireEvent.click(button);
    await vi.waitFor(() => expect(app.store.getState().profile).toEqual(remote));
    expect(updateProfile).toHaveBeenLastCalledWith(testTokens.accessToken, remote.displayName);
    expect(screen.getByText(/@alice/)).toBeDefined();
  });

  it("keeps the previous profile if sending a name fails", async () => {
    const app = renderAt("/profile", {
      session: sharedSession(ready()).tab(),
      api: authApi({ updateProfile: async () => { throw new Error("sensitive upstream message"); } }),
    });
    const form = await screen.findByRole("form", { name: "Изменение имени" });
    enter("Отображаемое имя", "New name");
    fireEvent.submit(form);
    expect((await within(form).findByRole("alert")).textContent).toBe("Не удалось сохранить имя. Попробуйте ещё раз.");
    expect(app.store.getState().profile).toEqual(testProfile);
  });

  it("renames a visible author without moving a manually scrolled history", async () => {
    let authorName = "Previous author";
    const app = renderAt(`/chats/${chatId}`, {
      session: sharedSession(ready()).tab(),
      messageApi: {
        read: async () => ({ messages: [{
          id: "history-row", chatId, clientId: "history-row", authorId: "other", authorName,
          revision: 1, text: "Existing text", deleted: false, createdAt: 10,
        }] }),
        send: async () => { throw new Error("unexpected send"); },
        edit: async () => { throw new Error("unexpected edit"); },
        remove: async () => { throw new Error("unexpected remove"); },
      },
    });
    const author = await screen.findByText("Previous author");
    const viewport = author.closest<HTMLElement>(".message-scroll");
    expect(viewport).not.toBeNull();
    if (!viewport) throw new Error("History viewport is missing");
    Object.defineProperties(viewport, {
      clientHeight: { value: 160 },
      scrollHeight: { value: 600 },
    });
    viewport.scrollTop = 90;
    fireEvent.scroll(viewport);
    authorName = "Current author";
    await act(async () => app.messageActions.refresh());
    expect(screen.getByText("Current author")).toBe(author);
    expect(screen.getByText("Existing text")).toBeDefined();
    expect(viewport.scrollTop).toBe(90);
  });

  it("shows field-specific password errors, prevents repeats and clears secrets on success", async () => {
    const completion = deferred<void>();
    const changePassword = vi.fn()
      .mockRejectedValueOnce(new AuthError("incorrect_current_password"))
      .mockImplementationOnce(() => completion.promise);
    const storage = sharedSession(ready());
    const app = renderAt("/profile", { session: storage.tab(), api: authApi({ changePassword }) });
    const form = await screen.findByRole("form", { name: "Смена пароля" });
    const fields = ["Текущий пароль", "Новый пароль", "Повтор нового пароля"];
    enter(fields[0], "Previous1!");
    for (const [password, confirmation, field, message] of [
      ["Next2!", "Other3!", fields[2], /не совпадают/],
      ["Previous1!", "Previous1!", fields[1], /отличаться/],
      ["Aa1!x", "Aa1!x", fields[1], /от 6 до 64/],
      ["Next2!я", "Next2!я", fields[1], /Допустимы/],
      ["NoDigit!", "NoDigit!", fields[1], /Добавьте/],
    ] as const) {
      enter(fields[1], password);
      enter(fields[2], confirmation);
      fireEvent.submit(form);
      const error = within(form).getByRole("alert");
      expect(error.textContent).toMatch(message);
      expect(within(form).getByLabelText(field, { exact: true }).getAttribute("aria-describedby")).toBe(error.id);
    }
    expect(changePassword).not.toHaveBeenCalled();
    enter(fields[1], "Next2!");
    enter(fields[2], "Next2!");
    fireEvent.submit(form);
    const rejected = await within(form).findByRole("alert");
    expect(rejected.textContent).toBe("Текущий пароль неверен.");
    expect(within(form).getByLabelText(fields[0]).getAttribute("aria-describedby")).toBe(rejected.id);
    fireEvent.submit(form);
    fireEvent.submit(form);
    await vi.waitFor(() => expect(changePassword).toHaveBeenCalledTimes(2));
    expect(within(form).getByRole<HTMLButtonElement>("button").disabled).toBe(true);
    const publicData = JSON.stringify([app.store.getState(), storage.read()]);
    expect(publicData).not.toMatch(/Previous1!|Next2!/);
    await act(async () => completion.resolve());
    expect(within(form).getByRole("status").textContent).toBe("Пароль изменён.");
    for (const field of fields) expect(within(form).getByLabelText<HTMLInputElement>(field, { exact: true }).value).toBe("");
    expect(app.store.getState().session).toBe("authenticated");
    expect(storage.read()).toEqual(ready());
  });

  it("waits for restoration and opens the same direct chat route after reload", async () => {
    const connect = vi.fn(() => () => {});
    const profile = deferred<typeof testProfile>();
    renderAt(`/chats/${chatId}`, {
      session: sharedSession(ready()).tab(),
      api: authApi({ getMe: () => profile.promise }),
      socket: { connect },
    });

    expect(screen.getByText("Восстанавливаем сеанс…")).toBeDefined();
    expect(connect).not.toHaveBeenCalled();
    await act(async () => profile.resolve(testProfile));
    expect(await screen.findByText("В этом диалоге пока нет сообщений.")).toBeDefined();
    expect(screen.getByRole("form", { name: "Редактор" })).toBeDefined();
    expect(screen.getByLabelText("Current path").textContent).toBe(`/chats/${chatId}`);
    expect(connect).toHaveBeenCalledTimes(1);
  });

  it("keeps restricted dialog content hidden", async () => {
    renderAt(`/chats/${chatId}`, {
      session: sharedSession(ready()).tab(),
      dialogApi: {
        ...dialogApi,
        getChat: async () => { throw new ConnectError("restricted", Code.NotFound); },
      },
    });
    expect(await screen.findByText("Диалог недоступен.")).toBeDefined();
    expect(screen.queryByRole("region", { name: "История и статусы" })).toBeNull();
  });

  it("keeps the edit draft at a conflict and lets the author retry with the saved revision", async () => {
    const own = { id: "mine", chatId, clientId: "mine", authorId: testProfile.id, authorName: "Alice",
      revision: 1, text: "Начальный текст", deleted: false, createdAt: 10 };
    const peer = { ...own, id: "peer", authorId: "other", authorName: "Bob", text: "Чужое сообщение" };
    let current = own;
    const edit = vi.fn<MessageApi["edit"]>().mockImplementationOnce(async () => {
      current = { ...own, revision: 2, text: "Правка в другой вкладке" };
      throw new ConnectError("stale revision", Code.Aborted);
    }).mockImplementationOnce(async (_chatId, _messageId, revision, text) => ({
      ...current, text, revision: revision + 1, editedAt: 20,
    }));
    const remove = vi.fn<MessageApi["remove"]>().mockResolvedValue({ id: "mine", revision: 4 });
    renderAt(`/chats/${chatId}`, {
      session: sharedSession(ready()).tab(),
      messageApi: {
        read: async () => ({ messages: [current, peer] }),
        send: async () => own,
        edit,
        remove,
      },
    });
    const ownRow = within((await screen.findByText(own.text)).closest("li")!);
    const peerRow = within(screen.getByText(peer.text).closest("li")!);
    expect(peerRow.queryByRole("button")).toBeNull();
    fireEvent.click(ownRow.getByRole("button", { name: "Редактировать" }));
    expect(ownRow.getByRole<HTMLTextAreaElement>("textbox").value).toBe(own.text);
    enter("Текст правки", "Мой черновик");
    fireEvent.click(ownRow.getByRole("button", { name: "Сохранить" }));
    await ownRow.findByRole("alert");
    expect(ownRow.getByText("Правка в другой вкладке")).toBeDefined();
    expect(ownRow.getByRole<HTMLTextAreaElement>("textbox").value).toBe("Мой черновик");
    expect(edit.mock.calls).toEqual([[chatId, "mine", 1, "Мой черновик"]]);
    fireEvent.click(ownRow.getByRole("button", { name: "Повторить с новой версией" }));
    await ownRow.findByText("Мой черновик");
    expect(ownRow.getByText("изменено")).toBeDefined();
    expect(edit).toHaveBeenLastCalledWith(chatId, "mine", 2, "Мой черновик");
    await act(async () => fireEvent.click(ownRow.getByRole("button", { name: "Удалить" })));
    expect(remove).toHaveBeenCalledExactlyOnceWith(chatId, "mine");
    expect(screen.queryByText("Мой черновик")).toBeNull();
  });

  it.each(["/", "/chats", "/profile", `/chats/${chatId}`])("protects %s without starting a socket", (path) => {
    const connect = vi.fn(() => () => {});
    renderAt(path, { socket: { connect } });

    expect(screen.getByRole("heading", { name: "Вход" })).toBeDefined();
    expect(screen.getByLabelText("Current path").textContent).toBe("/login");
    expect(connect).not.toHaveBeenCalled();
  });

  it("ends realtime and clears protected state on logout", async () => {
    const close = vi.fn();
    const logout = vi.fn(async () => {});
    const app = renderAt(`/chats/${chatId}`, {
      session: sharedSession(ready()).tab(),
      api: authApi({ logout }),
      socket: { connect: () => close },
    });
    await screen.findByRole("region", { name: "История и статусы" });
    act(() => app.actions.selectChat(chatId));
    fireEvent.click(screen.getByRole("button", { name: "Выйти" }));

    await screen.findByRole("heading", { name: "Вход" });
    expect(logout).toHaveBeenCalledExactlyOnceWith(testTokens.accessToken);
    expect(close).toHaveBeenCalledTimes(1);
    expect(app.store.getState()).toMatchObject({ profile: null, selectedChatId: null, connection: "closed" });
    expect(screen.queryByRole("region", { name: "История и статусы" })).toBeNull();
  });

  it("shows the not-found screen for an unknown path", () => {
    renderAt("/unknown/path");

    expect(screen.getByRole("heading", { name: "Страница не найдена" })).toBeDefined();
  });
});

describe("auth forms", () => {
  it("requires login fields, blocks duplicate submission and opens dialogs on success", async () => {
    const response = deferred<typeof testTokens>();
    const login = vi.fn(() => response.promise);
    renderAt("/login", { api: authApi({ login }) });

    const submit = screen.getByRole<HTMLButtonElement>("button", { name: "Войти" });
    const form = screen.getByRole("form", { name: "Вход" });
    expect(submit.disabled).toBe(true);
    fireEvent.submit(form);
    expect(login).not.toHaveBeenCalled();
    enter("Username или e-mail", "alice");
    enter("Пароль", "App#123");
    expect(submit.disabled).toBe(false);
    fireEvent.submit(form);
    fireEvent.submit(form);
    expect(submit.disabled).toBe(true);
    await vi.waitFor(() => expect(login).toHaveBeenCalledExactlyOnceWith({ identifier: "alice", password: "App#123" }));
    await act(async () => response.resolve(testTokens));
    expect(screen.getByLabelText("Current path").textContent).toBe("/chats");
  });

  it("requires all four registration fields and links conflict errors to the right inputs", async () => {
    const register = vi.fn(async () => testTokens)
      .mockRejectedValueOnce(new AuthError("username_taken"))
      .mockRejectedValueOnce(new AuthError("email_taken"));
    renderAt("/login", { api: authApi({ register }) });
    fireEvent.click(screen.getByRole("button", { name: "Создать аккаунт" }));
    enter("Username", "alice");
    enter("Пароль", "App#123");

    const submit = screen.getByRole<HTMLButtonElement>("button", { name: "Зарегистрироваться" });
    expect(submit.disabled).toBe(true);
    enter("Отображаемое имя", "Alice");
    expect(submit.disabled).toBe(true);
    enter("E-mail", "alice@example.test");
    fireEvent.click(submit);

    const error = await screen.findByRole("alert");
    expect(error.textContent).toBe("Этот username уже занят.");
    expect(screen.getByLabelText("Username").getAttribute("aria-describedby")).toBe(error.id);
    expect(screen.getByLabelText("Current path").textContent).toBe("/login");
    enter("Username", "new_alice");
    fireEvent.click(submit);
    const emailError = await screen.findByRole("alert");
    expect(emailError.textContent).toBe("Этот e-mail уже занят.");
    expect(screen.getByLabelText("E-mail").getAttribute("aria-describedby")).toBe(emailError.id);
    expect(screen.getByLabelText("Current path").textContent).toBe("/login");
    enter("E-mail", "new@example.test");
    fireEvent.click(submit);
    await vi.waitFor(() => expect(screen.getByLabelText("Current path").textContent).toBe("/chats"));
    expect(register).toHaveBeenLastCalledWith({
      identifier: "new_alice", email: "new@example.test", displayName: "Alice", password: "App#123",
    });
  });

  it.each([
    ["Aa1!b", /от 6 до 64/],
    ["Aa1!" + "b".repeat(61), /от 6 до 64/],
    ["Aa1!🙂bc", /Допустимы латинские/],
    ["aaaaa1!", /Добавьте заглавную/],
  ])("shows the violated password rule before sending a request", (password, message) => {
    const register = vi.fn(async () => testTokens);
    renderAt("/login", { api: authApi({ register }) });
    fireEvent.click(screen.getByRole("button", { name: "Создать аккаунт" }));
    enter("Username", "alice");
    enter("E-mail", "alice@example.test");
    enter("Отображаемое имя", "Alice");
    enter("Пароль", password);
    fireEvent.click(screen.getByRole("button", { name: "Зарегистрироваться" }));

    const error = screen.getByRole("alert");
    expect(error.textContent).toMatch(message);
    expect(error.textContent).not.toContain(password);
    expect(screen.getByLabelText("Пароль").getAttribute("aria-describedby")).toBe(error.id);
    expect(register).not.toHaveBeenCalled();
  });

  it.each([
    ["unauthenticated", "Неверный username, e-mail или пароль."],
    ["login_limited", "Слишком много попыток входа. Попробуйте позже."],
    ["unavailable", "Сервис авторизации временно недоступен. Попробуйте ещё раз."],
  ] as const)("shows safe feedback for %s without signing in", async (reason, message) => {
    const login = vi.fn(async () => { throw new AuthError(reason); });
    const app = renderAt("/login", { api: authApi({ login }) });
    enter("Username или e-mail", "alice");
    enter("Пароль", "old-pw");
    fireEvent.click(screen.getByRole("button", { name: "Войти" }));

    expect((await screen.findByRole("alert")).textContent).toBe(message);
    expect(login).toHaveBeenCalledTimes(1);
    expect(app.store.getState().session).toBe("anonymous");
  });

  it.each([
    ["Username", "ab", /От 3 до 32/],
    ["Username", "a".repeat(33), /От 3 до 32/],
    ["Username", "a-lice", /подчёркивание/],
    ["E-mail", "invalid", /корректный e-mail/],
  ] as const)("validates the registration field %s", (field, input, message) => {
    const register = vi.fn(async () => testTokens);
    renderAt("/login", { api: authApi({ register }) });
    fireEvent.click(screen.getByRole("button", { name: "Создать аккаунт" }));
    enter("Username", "alice");
    enter("E-mail", "alice@example.test");
    enter("Отображаемое имя", "Alice");
    enter("Пароль", "App#123");
    enter(field, input);
    fireEvent.click(screen.getByRole("button", { name: "Зарегистрироваться" }));

    const error = screen.getByRole("alert");
    expect(error.textContent).toMatch(message);
    expect(screen.getByLabelText(field).getAttribute("aria-describedby")).toBe(error.id);
    expect(register).not.toHaveBeenCalled();
  });

  it("uses the same login field for email and shows the public username in the profile", async () => {
    const login = vi.fn(async () => testTokens);
    const storage = sharedSession();
    renderAt("/login", {
      api: authApi({ login, getMe: async () => ({ ...testProfile, username: "alice" }) }),
      session: storage.tab(),
    });
    enter("Username или e-mail", "alice@example.test");
    enter("Пароль", "App#123");
    fireEvent.click(screen.getByRole("button", { name: "Войти" }));
    fireEvent.click(await screen.findByRole("link", { name: "Профиль" }));

    expect(screen.getByText(/@alice/)).toBeDefined();
    expect(screen.queryByText(/alice@example\.test/)).toBeNull();
    expect(JSON.stringify(storage.read())).not.toContain("alice@example.test");
    expect(login).toHaveBeenCalledExactlyOnceWith({ identifier: "alice@example.test", password: "App#123" });
  });
});
