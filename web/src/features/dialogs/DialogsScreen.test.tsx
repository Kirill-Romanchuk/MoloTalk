import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";

import { AppProvider } from "../../app/AppProvider";
import { createApp } from "../../app/createApp";
import type { ChatSummary } from "../../state/store";
import type { DialogApi, GroupApi, SocketPort } from "../../sync/ports";
import { authApi, ready, sharedSession } from "../../sync/test/authFixtures";
import { DialogsScreen } from "./DialogsScreen";

const api = authApi();
const socket: SocketPort = { connect: () => () => {} };
const bobChat: ChatSummary = { id: "01ARZ3NDEKTSV4RRFFQ69G5FA4", title: "Bob", kind: "direct" };

function CurrentPath() {
  return <output aria-label="Текущий адрес">{useLocation().pathname}</output>;
}

function renderWith(dialogApi: DialogApi, groupApi?: GroupApi) {
  const app = createApp({ api, socket, dialogApi, groupApi, session: sharedSession(ready()).tab() });
  const selectChat = vi.spyOn(app.actions, "selectChat");
  render(
    <AppProvider app={app}>
      <MemoryRouter>
        <DialogsScreen />
        <CurrentPath />
      </MemoryRouter>
    </AppProvider>,
  );
  return { app, selectChat };
}

function fakeApi(overrides: Partial<DialogApi> = {}): DialogApi {
  return {
    listChats: async () => ({ chats: [bobChat] }),
    getChat: async () => bobChat,
    searchUsers: async () => [],
    createDirectChat: async () => bobChat,
    ...overrides,
  };
}

afterEach(cleanup);

describe("DialogsScreen", () => {
  it("loads the real list and selects its route", async () => {
    const { app, selectChat } = renderWith(fakeApi());
    const link = await screen.findByRole("link", { name: "Bob" });
    fireEvent.click(link);
    expect(selectChat).toHaveBeenCalledWith(bobChat.id);
    expect(app.store.getState().selectedChatId).toBe(bobChat.id);
    expect(link.getAttribute("aria-current")).toBe("page");
  });

  it("searches, creates, and navigates with the returned chat id", async () => {
    const peer = { id: "01ARZ3NDEKTSV4RRFFQ69G5FA2", displayName: "Bob" };
    const dialogApi = fakeApi({
      listChats: vi.fn().mockResolvedValueOnce({ chats: [] }).mockResolvedValue({ chats: [bobChat] }),
      searchUsers: vi.fn().mockResolvedValue([peer]),
      createDirectChat: vi.fn().mockResolvedValue(bobChat),
    });
    renderWith(dialogApi);
    expect(await screen.findByText("Диалогов пока нет.")).toBeDefined();
    fireEvent.change(screen.getByRole("searchbox", { name: "Найти собеседника" }), {
      target: { value: "Bo" },
    });
    fireEvent.click(await screen.findByRole("button", { name: "Bob" }));
    await waitFor(() => expect(screen.getByLabelText("Текущий адрес").textContent).toBe(`/chats/${bobChat.id}`));
    expect(dialogApi.searchUsers).toHaveBeenCalledWith("Bo");
    expect(dialogApi.createDirectChat).toHaveBeenCalledWith(peer.id);
    expect(screen.getAllByRole("link", { name: "Bob" })).toHaveLength(1);
  });

  it("lets the user retry creation without navigating on failure", async () => {
    const createDirectChat = vi.fn().mockRejectedValueOnce(new Error("offline")).mockResolvedValue(bobChat);
    renderWith(fakeApi({ searchUsers: async () => [{ id: "peer", displayName: "Bob" }], createDirectChat }));
    fireEvent.change(screen.getByRole("searchbox", { name: "Найти собеседника" }), {
      target: { value: "Bo" },
    });
    fireEvent.click(await screen.findByRole("button", { name: "Bob" }));
    expect((await screen.findByRole("alert")).textContent).toContain("Не удалось создать диалог");
    expect(screen.getByLabelText("Текущий адрес").textContent).toBe("/");
    fireEvent.click(screen.getByRole("button", { name: "Bob" }));
    await waitFor(() => expect(screen.getByLabelText("Текущий адрес").textContent).toBe(`/chats/${bobChat.id}`));
    expect(createDirectChat).toHaveBeenCalledTimes(2);
  });

  it("merges a later page using the API cursor", async () => {
    const second = { id: "second", title: "Carol", kind: "direct" } as const;
    const listChats = vi.fn().mockResolvedValueOnce({ chats: [bobChat], nextCursor: "opaque" })
      .mockResolvedValueOnce({ chats: [bobChat, second] });
    renderWith(fakeApi({ listChats }));
    fireEvent.click(await screen.findByRole("button", { name: "Загрузить ещё" }));
    await screen.findByRole("link", { name: "Carol" });
    expect(listChats).toHaveBeenLastCalledWith("opaque");
    expect(screen.getAllByRole("link", { name: "Bob" })).toHaveLength(1);
    expect(screen.queryByRole("button", { name: "Загрузить ещё" })).toBeNull();
  });

  it("reuses the creation key and selected participants after a failed group request", async () => {
    const group: ChatSummary = { id: "group", title: "Команда", kind: "group", members: [] };
    const createGroup = vi.fn<GroupApi["createGroup"]>().mockRejectedValueOnce(new Error("offline")).mockResolvedValue(group);
    const peer = { id: "bob", displayName: "Bob", username: "bobby" };
    renderWith(fakeApi({ searchUsers: async () => [peer] }), { createGroup, changeGroup: vi.fn() });
    fireEvent.click(screen.getByRole("button", { name: "Новая группа" }));
    const submit = screen.getByRole("button", { name: "Создать группу" });
    expect((submit as HTMLButtonElement).disabled).toBe(true);
    fireEvent.change(screen.getByRole("textbox", { name: "Название группы" }), { target: { value: "Команда" } });
    fireEvent.change(screen.getByRole("searchbox", { name: "Найти участника" }), { target: { value: "@bobby" } });
    fireEvent.click(await screen.findByRole("button", { name: "Добавить Bob (@bobby)" }));
    fireEvent.click(submit);
    expect((await screen.findByRole("alert")).textContent).toContain("Попробуйте ещё раз.");
    fireEvent.click(submit);
    await waitFor(() => expect(screen.getByLabelText("Текущий адрес").textContent).toBe("/chats/group"));
    expect(createGroup.mock.calls).toEqual([
      ["Команда", [peer.id], expect.stringMatching(/^[0-7][0-9A-HJKMNP-TV-Z]{25}$/u)],
      createGroup.mock.calls[0],
    ]);
  });
});
