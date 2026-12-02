import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { copyFile, mkdir, mkdtemp, readFile, readdir, rm, stat, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { delimiter, join } from "node:path";
import test from "node:test";
import { setTimeout as delay } from "node:timers/promises";

const fakeDocker = `#!/usr/bin/env bash
set -euo pipefail
if [[ "$1" != compose ]]; then
  for last in "$@"; do :; done
  [[ "$last" == label=com.docker.compose.project=molotalk-e2e-* ]] || exit 81
  if [[ -f "$BROWSER_E2E_TEST_STATE" ]]; then
    [[ "$last" == "label=com.docker.compose.project=$(cat "$BROWSER_E2E_TEST_STATE")" ]] || exit 82
    echo test-resource
  fi
  exit 0
fi

for argument in "$@"; do
  case "$argument" in up|ps|down|exec) operation=$argument; break ;; esac
done
while [[ "$1" != -p ]]; do shift; done
project=$2
[[ "$project" == molotalk-e2e-* ]] || exit 83
case "$operation" in
  up)
    echo "$project" > "$BROWSER_E2E_TEST_STATE"
    echo "private setup output"
    if [[ "$BROWSER_E2E_TEST_MODE" == interrupted ]]; then exec sleep 60; fi
    ;;
  ps)
    [[ "$project" == "$(cat "$BROWSER_E2E_TEST_STATE")" ]] || exit 84
    echo '{"Service":"gateway","State":"running","Health":"healthy","Command":"secret-diagnostic","ExitCode":0}'
    echo '{"Service":"PRIVATE-TOKEN","State":"running","ExitCode":0}'
    ;;
  exec)
    [[ "$project" == "$(cat "$BROWSER_E2E_TEST_STATE")" ]] || exit 86
    ;;
  down)
    [[ "$project" == "$(cat "$BROWSER_E2E_TEST_STATE")" ]] || exit 85
    if [[ "$BROWSER_E2E_TEST_MODE" != cleanup ]]; then rm -- "$BROWSER_E2E_TEST_STATE"; fi
    ;;
esac
`;

const fakeNode = `#!/usr/bin/env bash
if [[ "$2" == ready && "$BROWSER_E2E_TEST_MODE" != missing-endpoint ]]; then exit 0; fi
exec "$BROWSER_E2E_TEST_NODE" "$@"
`;

const fakeNpm = `#!/usr/bin/env bash
echo 'Authorization: Bearer PRIVATE-TOKEN'
echo 'Test password: secret-diagnostic'
if [[ "$BROWSER_E2E_TEST_MODE" == scenario ]]; then
  printf '%s\n' 'browser reconnect failed 15ms' 'invalid report PRIVATE-TOKEN' >> "$MOLOTALK_E2E_SUMMARY"
  exit 7
fi
echo 'browser scenario ok 15ms' >> "$MOLOTALK_E2E_SUMMARY"
`;

async function fixture(t, mode) {
  const root = await mkdtemp(join(tmpdir(), "molotalk-browser-e2e-test-"));
  t.after(() => rm(root, { recursive: true, force: true }));
  await Promise.all(["bin", "deploy", "scripts/ci"].map((path) => mkdir(join(root, path), { recursive: true })));
  const state = join(root, "resources");
  await Promise.all([
    ...["browser-e2e-tools.mjs", "run-browser-e2e.sh", "avatar-commit-retry.sql"].map((name) =>
      copyFile(new URL(name, import.meta.url), join(root, "scripts/ci", name))),
    copyFile(new URL("../../deploy/generate-gateway-certs.sh", import.meta.url), join(root, "deploy/generate-gateway-certs.sh")),
    writeFile(join(root, ".env.example"), "HTTPS_PORT=443\nMINIO_S3_PORT=9000\n"),
    writeFile(join(root, "bin/docker"), fakeDocker, { mode: 0o700 }),
    writeFile(join(root, "bin/node"), fakeNode, { mode: 0o700 }),
    writeFile(join(root, "bin/npm"), fakeNpm, { mode: 0o700 }),
    writeFile(join(root, "foreign-project"), "keep"),
  ]);
  const child = spawn("bash", ["scripts/ci/run-browser-e2e.sh"], {
    cwd: root,
    env: {
      ...process.env,
      PATH: join(root, "bin") + delimiter + process.env.PATH,
      BROWSER_E2E_TEST_STATE: state,
      BROWSER_E2E_TEST_MODE: mode,
      BROWSER_E2E_TEST_NODE: process.execPath,
    },
    stdio: ["ignore", "pipe", "pipe"],
  });
  let output = "";
  child.stdout.on("data", (chunk) => { output += chunk; });
  child.stderr.on("data", (chunk) => { output += chunk; });
  const closed = new Promise((resolve, reject) => {
    child.on("error", reject);
    child.on("close", resolve);
  });
  return {
    child,
    state,
    async result() {
      const code = await closed;
      const directory = join(root, "reports", "browser-e2e");
      const projects = await readdir(directory);
      assert.equal(projects.length, 1);
      const report = await readFile(join(directory, projects[0], "run.txt"), "utf8");
      assert.doesNotMatch(output + report, /PRIVATE-TOKEN|secret-diagnostic|private setup output/);
      assert.equal(await readFile(join(root, "foreign-project"), "utf8"), "keep");
      return { code, report };
    },
  };
}

test("missing loopback endpoint fails setup and cleans the owned Compose project", async (t) => {
  const run = await fixture(t, "missing-endpoint");
  const { code, report } = await run.result();
  assert.notEqual(code, 0);
  assert.match(report, /^stage setup failed /m);
  assert.doesNotMatch(report, /^stage scenario /m);
  assert.match(report, /^stage cleanup ok /m);
  await assert.rejects(stat(run.state), { code: "ENOENT" });
});

test("scenario failure survives cleanup and publishes only safe step and service fields", async (t) => {
  const run = await fixture(t, "scenario");
  const { code, report } = await run.result();
  assert.equal(code, 7);
  assert.match(report, /^stage setup ok /m);
  assert.match(report, /^browser reconnect failed 15ms$/m);
  assert.match(report, /^stage scenario failed /m);
  assert.match(report, /^service gateway running health=healthy exit=0$/m);
  assert.match(report, /^stage cleanup ok /m);
  await assert.rejects(stat(run.state), { code: "ENOENT" });
});

test("leftover resources after down fail an otherwise successful run", async (t) => {
  const run = await fixture(t, "cleanup");
  const { code, report } = await run.result();
  assert.notEqual(code, 0);
  assert.match(report, /^stage scenario ok /m);
  assert.match(report, /^stage cleanup failed /m);
});

test("TERM during startup cancels the setup and cleans its project", async (t) => {
  const run = await fixture(t, "interrupted");
  for (let attempt = 0; attempt < 50; attempt += 1) {
    if (await stat(run.state).then(() => true, () => false)) break;
    await delay(50);
  }
  assert.ok(await stat(run.state));
  assert.equal(run.child.kill("SIGTERM"), true);
  const { code, report } = await run.result();
  assert.equal(code, 143);
  assert.match(report, /^stage setup failed /m);
  assert.match(report, /^stage cleanup ok /m);
  await assert.rejects(stat(run.state), { code: "ENOENT" });
});
