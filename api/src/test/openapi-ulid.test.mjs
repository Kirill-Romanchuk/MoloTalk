// Публикация ULID pattern: чтение правила, правка OpenAPI-текста, обёртка
// плагина Buf и согласованность golden. Зависимостей и сети не требует.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import test from "node:test";

import { publishUlidPattern, readUlidRule } from "../../openapi/ulid-pattern.mjs";
import { rewriteJsonFiles, splitFields } from "../../openapi/ulid-pattern-plugin.mjs";

const apiDir = path.resolve(import.meta.dirname, "../..");
const pluginPath = path.join(apiDir, "openapi/ulid-pattern-plugin.mjs");
const rulesPath = path.join(apiDir, "proto/molotalk/v1/rules.proto");
const rulesProto = fs.readFileSync(rulesPath, "utf8");
const goldenPath = path.join(apiDir, "gen/openapi/public.json");
const ULID_PATTERN = "^[0-7][0-9A-HJKMNP-TV-Z]{25}$";
const MARKER = "molotalk.v1.ulid = true // must be a ULID\\n";

const rule = readUlidRule(rulesProto);

// Независимая от плагина сборка protobuf-кадров (проверка рамки обёртки).
function varint(value) {
  const bytes = [];
  let rest = value;
  while (rest >= 0x80) {
    bytes.push((rest % 0x80) | 0x80);
    rest = Math.floor(rest / 0x80);
  }
  bytes.push(rest);
  return Buffer.from(bytes);
}
const lenField = (number, body) => {
  const buffer = Buffer.isBuffer(body) ? body : Buffer.from(body, "utf8");
  return Buffer.concat([varint(number * 8 + 2), varint(buffer.length), buffer]);
};
const varintField = (number, value) => Buffer.concat([varint(number * 8), varint(value)]);
const fileEntry = (name, content, extra = []) =>
  lenField(15, Buffer.concat([lenField(1, name), ...extra, lenField(15, content)]));

function sampleDocument() {
  return [
    "{",
    '  "components": {',
    '    "schemas": {',
    '      "molotalk.v1.Sample": {',
    '        "properties": {',
    '          "id": {',
    '            "type": "string",',
    '            "title": "id",',
    `            "description": "${MARKER}"`,
    "          },",
    '          "owner": {',
    '            "type": [',
    '              "string",',
    '              "null"',
    "            ],",
    `            "description": "${MARKER}"`,
    "          },",
    '          "ids": {',
    '            "type": "array",',
    '            "items": {',
    '              "type": "string",',
    `              "description": "${MARKER}"`,
    "            },",
    '            "maxItems": 5',
    "          },",
    '          "note": {',
    '            "type": "string",',
    '            "description": "обычный текст <без правила>"',
    "          }",
    "        }",
    "      }",
    "    }",
    "  }",
    "}",
  ].join("\n");
}

test("rule is read from the single CEL rule in rules.proto", () => {
  assert.equal(rule.id, "molotalk.v1.ulid");
  assert.equal(rule.pattern, ULID_PATTERN);
  assert.equal(rule.marker, "molotalk.v1.ulid = true // must be a ULID\n");
});

test("rule reading rejects anything but the pinned CEL form", () => {
  const cases = {
    "another expression": rulesProto.replace("!rule || this.matches(", "!rule || size(this) == 26 && this.matches("),
    "no rule": rulesProto.replace(/expression:.*/, 'expression: "true"'),
    "backslash in regex": rulesProto.replace("[0-9A-HJKMNP-TV-Z]", "[0-9A-HJKMNP-TV-Z\\\\d]"),
    "other id": rulesProto.replace('"molotalk.v1.ulid"', '"molotalk.v1.other"'),
    "invalid regex": rulesProto.replace("{25}", "{25"),
    "two rules": `${rulesProto}\n${rulesProto}`,
  };
  for (const [name, text] of Object.entries(cases)) {
    assert.throws(() => readUlidRule(text), /rules\.proto/, name);
  }
});

test("pattern is inserted before each marked description with the same indentation", () => {
  const input = sampleDocument();
  const { text, count } = publishUlidPattern(input, rule);
  assert.equal(count, 3);

  const before = input.split("\n");
  const after = text.split("\n");
  assert.equal(after.length, before.length + 3);
  const kept = after.filter((line) => !line.includes('"pattern"'));
  assert.deepEqual(kept, before, "only pattern lines are added");

  for (const [index, line] of after.entries()) {
    if (!line.includes('"pattern"')) continue;
    const next = after[index + 1];
    assert.equal(line, `${next.match(/^\s*/)[0]}"pattern": "${ULID_PATTERN}",`);
    assert.ok(next.includes(MARKER));
  }

  const schema = JSON.parse(text).components.schemas["molotalk.v1.Sample"].properties;
  assert.equal(schema.id.pattern, ULID_PATTERN);
  assert.deepEqual(schema.owner.type, ["string", "null"]);
  assert.equal(schema.owner.pattern, ULID_PATTERN);
  assert.equal(schema.ids.items.pattern, ULID_PATTERN);
  assert.equal(schema.ids.pattern, undefined, "pattern belongs to items, not to the array");
  assert.equal(schema.note.pattern, undefined);
});

test("description with extra text around the marker is still published", () => {
  const input = sampleDocument().replace(`"${MARKER}"`, `"Идентификатор.\\n${MARKER}"`);
  assert.equal(publishUlidPattern(input, rule).count, 3);
});

test("publication fails loudly when the plugin markup changes", () => {
  const input = sampleDocument();
  const cases = [
    ["no marked nodes", '{"a": {"description": "text"}}', /не содержит узлов/],
    ["unknown markup", input.replace(MARKER, "molotalk.v1.ulid is required"), /неизвестная разметка/],
    ["pattern already present", input.replace('"title": "id",', `"title": "id",\n"pattern": "x",`), /уже имеет pattern/],
    ["minified document", JSON.stringify(JSON.parse(input)), /разложен по строкам/],
    ["invalid JSON", "{", /JSON/],
  ];
  for (const [name, text, message] of cases) {
    assert.throws(() => publishUlidPattern(text, rule), message, name);
  }
});

test("a second publication is refused instead of duplicating keys", () => {
  const once = publishUlidPattern(sampleDocument(), rule).text;
  assert.throws(() => publishUlidPattern(once, rule), /уже имеет pattern/);
});

function stripPatternLines(text) {
  return text
    .split("\n")
    .filter((line) => line.trim() !== `"pattern": "${ULID_PATTERN}",`)
    .join("\n");
}

test("golden public.json publishes the ULID pattern on every marked node", () => {
  const golden = fs.readFileSync(goldenPath, "utf8");
  const document = JSON.parse(golden);
  const marked = [];
  (function walk(value) {
    if (Array.isArray(value)) return value.forEach(walk);
    if (value === null || typeof value !== "object") return;
    if (typeof value.description === "string" && value.description.includes(rule.id)) marked.push(value);
    Object.values(value).forEach(walk);
  })(document);

  assert.equal(marked.length, 62, "ULID nodes in public proto");
  for (const node of marked) {
    assert.equal(node.pattern, ULID_PATTERN);
    assert.ok(node.type === "string" || (Array.isArray(node.type) && node.type.includes("string")));
  }
  assert.equal(golden.split(`"pattern": "${ULID_PATTERN}"`).length - 1, 62);
});

test("golden is exactly the plugin output plus pattern lines (reproducible)", () => {
  const golden = fs.readFileSync(goldenPath, "utf8");
  const pluginOutput = stripPatternLines(golden);
  assert.notEqual(pluginOutput, golden);
  const first = publishUlidPattern(pluginOutput, rule).text;
  const second = publishUlidPattern(pluginOutput, rule).text;
  assert.equal(first, golden);
  assert.equal(second, first);
});

test("other patterns of the public document are untouched", () => {
  const golden = fs.readFileSync(goldenPath, "utf8");
  const others = stripPatternLines(golden).split("\n").filter((line) => line.includes('"pattern"'));
  assert.equal(others.length, 5);
});

test("response rewriting keeps service fields and non-JSON files byte for byte", () => {
  const supported = varintField(2, 3);
  const minimum = varintField(3, 998);
  const maximum = varintField(4, 1001);
  const text = fileEntry("gen/notes.txt", "keep\nмир");
  const unknownInFile = lenField(2, "insertion");
  const json = fileEntry("gen/openapi/public.json", sampleDocument(), [unknownInFile]);
  const tail = fileEntry("gen/openapi/second.json", sampleDocument());
  const input = Buffer.concat([supported, text, json, minimum, tail, maximum]);

  const { bytes, rewritten } = rewriteJsonFiles(input, (content) => publishUlidPattern(content, rule).text);
  assert.equal(rewritten, 2);

  const fields = splitFields(bytes);
  const original = splitFields(input);
  assert.equal(fields.length, original.length);
  for (const index of [0, 1, 3, 5]) {
    assert.ok(fields[index].raw.equals(original[index].raw), `field ${index} is unchanged`);
  }
  for (const index of [2, 4]) {
    const inner = splitFields(fields[index].value);
    assert.equal(inner[0].value.toString(), index === 2 ? "gen/openapi/public.json" : "gen/openapi/second.json");
    if (index === 2) assert.equal(inner[1].value.toString(), "insertion", "unknown file field is kept");
    const content = inner.at(-1).value.toString();
    assert.equal(content, publishUlidPattern(sampleDocument(), rule).text);
  }
});

test("a response with an error and malformed frames are handled explicitly", () => {
  const failed = Buffer.concat([lenField(1, "plugin failed"), fileEntry("a.json", "{}")]);
  const result = rewriteJsonFiles(failed, () => {
    throw new Error("must not be called");
  });
  assert.equal(result.rewritten, 0);
  assert.ok(result.bytes.equals(failed));

  assert.throws(() => splitFields(Buffer.from([0x7a, 0x05, 0x01])), /обрыв/);
  assert.throws(() => splitFields(Buffer.from([0x0b])), /тип провода/);
  const twoContents = lenField(15, Buffer.concat([lenField(1, "a.json"), lenField(15, "{}"), lenField(15, "{}")]));
  assert.throws(() => rewriteJsonFiles(twoContents, (x) => x), /одно поле content/);
});

function fakePlugin(responseHex, exitCode = 0) {
  // Внутренний плагин читает запрос, проверяет его и отвечает заранее собранным кадром.
  return [
    "-e",
    `const chunks=[];process.stdin.on("data",c=>chunks.push(c));process.stdin.on("end",()=>{` +
      `const request=Buffer.concat(chunks);` +
      `if(request.toString("utf8")!=="request-bytes"){process.stderr.write("request was changed");process.exit(9)}` +
      `process.stdout.write(Buffer.from("${responseHex}","hex"));process.exit(${exitCode})})`,
  ];
}

function runWrapper(innerArguments, extra = ["--rules=" + rulesPath]) {
  return spawnSync(process.execPath, [pluginPath, ...extra, "--", process.execPath, ...innerArguments], {
    input: "request-bytes",
    cwd: apiDir,
  });
}

test("the wrapper forwards the request unchanged and publishes the pattern deterministically", () => {
  const response = Buffer.concat([varintField(2, 3), fileEntry("gen/openapi/public.json", sampleDocument())]);
  const first = runWrapper(fakePlugin(response.toString("hex")));
  const second = runWrapper(fakePlugin(response.toString("hex")));
  assert.equal(first.status, 0, first.stderr.toString());
  assert.ok(first.stdout.equals(second.stdout), "two runs give identical bytes");

  const fields = splitFields(first.stdout);
  assert.ok(fields[0].raw.equals(varintField(2, 3)));
  const content = splitFields(fields[1].value).at(-1).value.toString();
  assert.equal(content, publishUlidPattern(sampleDocument(), rule).text);
});

test("the wrapper fails with a non-zero code on every unsafe condition", () => {
  const plain = Buffer.concat([fileEntry("gen/openapi/public.json", '{\n  "a": {\n    "description": "text"\n  }\n}')]);
  const noJson = fileEntry("gen/notes.txt", "x");
  const good = fileEntry("gen/openapi/public.json", sampleDocument());

  const cases = [
    ["marker is missing", runWrapper(fakePlugin(plain.toString("hex"))), /не содержит узлов/],
    ["no JSON file", runWrapper(fakePlugin(noJson.toString("hex"))), /ни одного \.json/],
    ["inner plugin exits with an error", runWrapper(fakePlugin(good.toString("hex"), 3)), /завершился с кодом 3/],
    ["inner plugin cannot start", runWrapper(["--no-such-flag"]), /завершился с кодом/],
    ["rules file is missing", runWrapper(fakePlugin(good.toString("hex")), ["--rules=missing.proto"]), /missing\.proto/],
  ];
  for (const [name, result, message] of cases) {
    assert.notEqual(result.status, 0, name);
    assert.match(result.stderr.toString(), message, name);
  }

  const usage = spawnSync(process.execPath, [pluginPath], { input: "", cwd: apiDir });
  assert.notEqual(usage.status, 0);
  assert.match(usage.stderr.toString(), /использование/);
});
