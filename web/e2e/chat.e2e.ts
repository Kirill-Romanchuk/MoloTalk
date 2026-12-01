import { fromBinary } from "@bufbuild/protobuf";
import { expect, test, type Browser, type Page, type WebSocketRoute } from "@playwright/test";
import { randomBytes } from "node:crypto";
import { GatewayEnvelopeSchema } from "../../api/src/gen/molotalk/v1/gateway_pb.ts";

const chatPath = /\/chats\/[0-9A-HJKMNP-TV-Z]{26}$/u;
const historyPath = "**/molotalk.v1.ChatService/GetMessages";
const firstMessage = "Сообщение в две вкладки";
const secondMessage = "Сообщение за время разрыва";

function account(role: string) {
  const username = `${role}_${randomBytes(6).toString("hex")}`;
  return {
    username, name: role,
    email: `${username}@example.test`,
    password: `Aa1!${randomBytes(16).toString("hex")}`,
  };
}

async function localContext(browser: Browser, baseURL: string) {
  const context = await browser.newContext({ baseURL, ignoreHTTPSErrors: true, serviceWorkers: "block" });
  await context.route("**/*", (route) => new URL(route.request().url()).origin === baseURL
    ? route.continue()
    : route.abort());
  return context;
}

async function register(page: Page, user: ReturnType<typeof account>) {
  await page.getByRole("button", { name: "Создать аккаунт" }).click();
  await page.getByLabel("Отображаемое имя").fill(user.name);
  await page.getByLabel("Username", { exact: true }).fill(user.username);
  await page.getByLabel("E-mail", { exact: true }).fill(user.email);
  await page.getByLabel("Пароль", { exact: true }).fill(user.password);
  await page.getByRole("button", { name: "Зарегистрироваться" }).click();
  await expect(page).toHaveURL(/\/chats$/u);
}

async function submitLogin(page: Page, username: string, password: string) {
  await page.getByLabel("Username или e-mail").fill(username);
  await page.getByLabel("Пароль", { exact: true }).fill(password);
  await page.getByRole("button", { name: "Войти", exact: true }).click();
}

async function logout(page: Page) {
  await page.getByRole("button", { name: "Выйти", exact: true }).click();
  await expect(page).toHaveURL(/\/login$/u);
}

async function monitorChat(page: Page) {
  let blocked = false;
  let route: WebSocketRoute | undefined;
  let readyCount = 0;
  const delivered = new Set<string>();

  await page.route(historyPath, (request) => blocked ? request.abort() : request.fallback());
  await page.routeWebSocket("**/ws", async (socket) => {
    if (blocked) {
      await socket.close({ code: 4008 });
      return;
    }
    route = socket;
    const server = socket.connectToServer();
    server.onMessage((data) => {
      if (typeof data !== "string") {
        const { payload } = fromBinary(GatewayEnvelopeSchema, new Uint8Array(data));
        if (payload.case === "ready") readyCount += 1;
        if (payload.case === "serverEvent" && payload.value.event.case === "messageCreated") {
          const text = payload.value.event.value.text;
          if (text) delivered.add(text);
        }
      }
      socket.send(data);
    });
  });

  return {
    readyCount: () => readyCount,
    delivered: (text: string) => delivered.has(text),
    async disconnect() {
      if (!route) throw new Error("Client WebSocket was not established");
      blocked = true;
      await route.close({ code: 4008 });
    },
    reconnect() { blocked = false; },
  };
}

function message(page: Page, text: string) {
  return page.getByRole("region", { name: "История и статусы" }).getByText(text, { exact: true });
}

async function send(page: Page, text: string) {
  const form = page.getByRole("form", { name: "Редактор" });
  await form.getByLabel("Текст сообщения").fill(text);
  await form.getByRole("button", { name: "Отправить", exact: true }).click();
  await expect(message(page, text)).toHaveCount(1);
}

async function retryFirstSend(page: Page) {
  const form = page.getByRole("form", { name: "Редактор" });
  const submit = form.getByRole("button", { name: "Отправить", exact: true });
  await expect(submit).toBeDisabled();
  await page.route("**/molotalk.v1.ChatService/SendMessage", (route) => route.abort(), { times: 1 });
  await form.getByLabel("Текст сообщения").fill(firstMessage);
  await submit.click();
  await expect(form.getByRole("status")).toHaveText("Не отправлено");
  await expect(form.getByLabel("Текст сообщения")).toHaveValue(firstMessage);
  await form.getByRole("button", { name: "Повторить отправку" }).click();
  await expect(message(page, firstMessage)).toHaveCount(1);
}

test("authenticated chat live delivery and reconnect", async ({ browser, baseURL }) => {
  if (!baseURL) throw new Error("Missing isolated Compose endpoint");
  const sender = account("alice");
  const recipient = account("bob");
  const senderContext = await localContext(browser, baseURL);
  const recipientContext = await localContext(browser, baseURL);

  try {
    const alice = await senderContext.newPage();
    const bob = await recipientContext.newPage();
    const secondTab = await recipientContext.newPage();
    const online = await monitorChat(bob);
    const interrupted = await monitorChat(secondTab);

    await test.step("registration", async () => {
      await alice.goto("/profile");
      await expect(alice).toHaveURL(/\/login$/u);
      await register(alice, sender);
      await logout(alice);
      await submitLogin(alice, sender.username, account("wrong").password);
      await expect(alice.getByRole("alert")).toHaveText("Неверный username, e-mail или пароль.");
      await alice.goto("/profile");
      await expect(alice).toHaveURL(/\/login$/u);
      await submitLogin(alice, sender.username, sender.password);
      await expect(alice).toHaveURL(/\/chats$/u);

      await bob.goto("/login");
      await register(bob, recipient);
    });

    await test.step("live-delivery", async () => {
      await alice.getByRole("searchbox", { name: "Найти собеседника" }).fill(recipient.username);
      await alice.getByRole("button", { name: `${recipient.name} (@${recipient.username})` }).click();
      await expect(alice).toHaveURL(chatPath);
      const dialog = new URL(alice.url()).pathname;
      await Promise.all([bob.goto(dialog), secondTab.goto(dialog)]);
      await expect.poll(online.readyCount).toBeGreaterThan(0);
      await expect.poll(interrupted.readyCount).toBeGreaterThan(0);
      await retryFirstSend(alice);
      for (const [page, live] of [[bob, online], [secondTab, interrupted]] as const) {
        await expect.poll(() => live.delivered(firstMessage)).toBe(true);
        await expect(message(page, firstMessage)).toHaveCount(1);
      }
    });

    await test.step("reconnect", async () => {
      const previousReady = interrupted.readyCount();
      let navigated = false;
      secondTab.on("framenavigated", (frame) => { if (frame === secondTab.mainFrame()) navigated = true; });
      await interrupted.disconnect();
      await send(alice, secondMessage);
      await expect.poll(() => online.delivered(secondMessage)).toBe(true);
      await expect(message(bob, secondMessage)).toHaveCount(1);
      await expect(message(secondTab, secondMessage)).toHaveCount(0);
      expect(interrupted.readyCount()).toBe(previousReady);

      const restored = secondTab.waitForResponse((response) =>
        response.url().endsWith("/molotalk.v1.ChatService/GetMessages") && response.ok()
        && interrupted.readyCount() > previousReady, { timeout: 25_000 });
      interrupted.reconnect();
      await restored;
      await expect.poll(interrupted.readyCount).toBeGreaterThan(previousReady);
      await expect(message(secondTab, secondMessage)).toHaveCount(1);
      expect(interrupted.delivered(secondMessage)).toBe(false);
      expect(navigated).toBe(false);
    });

    await test.step("logout", async () => {
      await logout(bob);
      await expect(secondTab).toHaveURL(/\/login$/u);
      await alice.goto("/profile");
      await expect(alice.getByRole("region", { name: "Профиль" })).toContainText(sender.username);
    });
  } finally {
    await Promise.all([senderContext.close(), recipientContext.close()]);
  }
});
