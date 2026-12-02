import { once } from "node:events";
import { readFile } from "node:fs/promises";
import https from "node:https";
import net from "node:net";

const services = new Set([
  "auth", "caddy", "chat", "gateway", "media", "migrate", "minio", "minio-init",
  "nats", "postgres", "presence", "redis",
]);
const states = new Set(["created", "running", "paused", "restarting", "removing", "exited", "dead"]);
const health = new Set(["starting", "healthy", "unhealthy"]);

async function ports() {
  const servers = [net.createServer(), net.createServer(), net.createServer()];
  try {
    await Promise.all(servers.map((server) => once(server.listen(0, "127.0.0.1"), "listening")));
    console.log(servers.map((server) => server.address().port).join(" "));
  } finally {
    for (const server of servers) server.close();
  }
}

function request(origin, path) {
  return new Promise((resolve, reject) => {
    // Both requests target the private, dynamically bound Caddy instance.
    const req = https.get({
      hostname: "127.0.0.1", servername: "localhost", port: origin.port, path,
      headers: { Host: origin.host }, rejectUnauthorized: false, signal: AbortSignal.timeout(3_000),
    }, (response) => {
      let body = "";
      response.setEncoding("utf8");
      response.on("error", reject);
      response.on("data", (chunk) => {
        body += chunk;
        if (body.length > 65_536) req.destroy(new Error("response limit"));
      });
      response.on("end", () => resolve({
        status: response.statusCode, contentType: response.headers["content-type"] ?? "", body,
      }));
    });
    req.on("error", reject);
  });
}

async function ready(baseURL) {
  const origin = new URL(baseURL);
  if (!/^https:\/\/localhost:[0-9]+$/u.test(baseURL) || origin.origin !== baseURL) return false;
  const status = await request(origin, "/caddy-healthz");
  if (status.status !== 200 || status.body.trim() !== "ok") return false;
  const shell = await request(origin, "/login");
  return shell.status === 200 && shell.contentType.startsWith("text/html") && shell.body.includes('id="root"');
}

async function reportServices() {
  process.stdin.setEncoding("utf8");
  let input = "";
  for await (const chunk of process.stdin) input += chunk;
  const content = input.trim();
  if (!content) return;
  const rows = content.startsWith("[") ? JSON.parse(content) : content.split("\n").map((line) => JSON.parse(line));
  for (const row of rows) {
    if (!services.has(row.Service) || !states.has(row.State)) continue;
    const status = health.has(row.Health) ? row.Health : "none";
    const code = Number.isInteger(row.ExitCode) && row.ExitCode >= 0 && row.ExitCode <= 255 ? row.ExitCode : 0;
    console.log(`service ${row.Service} ${row.State} health=${status} exit=${code}`);
  }
}

async function reportBrowser(path) {
  const content = await readFile(path, "utf8");
  const safeLine = /^browser (?:registration|live-delivery|reconnect|logout|scenario|group-setup|group-role|group-membership|group-removal|group-reconnect|avatar-setup|avatar-upload|avatar-commit-retry|avatar-reconcile|avatar-clear|avatar-visibility|attachment-accepted|attachment-restart|attachment-group) (?:ok|failed|skipped) [0-9]+ms$/u;
  for (const line of content.split(/\r?\n/u)) {
    if (safeLine.test(line)) console.log(line);
  }
}

const [action, input] = process.argv.slice(2);
try {
  switch (action) {
    case "ports":
      await ports();
      break;
    case "ready":
      if (!await ready(input)) process.exitCode = 1;
      break;
    case "services":
      await reportServices();
      break;
    case "browser":
      await reportBrowser(input);
      break;
    default:
      process.exitCode = 2;
  }
} catch {
  // Keep raw network errors and command output outside the diagnostics.
  process.exitCode = 1;
}
