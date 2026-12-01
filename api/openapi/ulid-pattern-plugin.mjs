#!/usr/bin/env node
// Обёртка локального плагина Buf для публичного OpenAPI.
//
// Использование в buf.gen.openapi.public.yaml:
//   local: [node, openapi/ulid-pattern-plugin.mjs, --rules=<rules.proto>, --, <плагин и аргументы>]
//
// Обёртка передаёт CodeGeneratorRequest внутреннему плагину без изменений,
// читает CodeGeneratorResponse и меняет только `content` файлов `*.json`:
// добавляет ULID `pattern` (см. ulid-pattern.mjs). Остальные поля ответа
// копируются побайтно. Разбор protobuf ограничен рамкой сообщения и не требует
// зависимостей, поэтому генерация не зависит от `npm ci`.
import { spawn } from "node:child_process";
import fs from "node:fs";
import { pathToFileURL } from "node:url";

import { publishUlidPattern, readUlidRule } from "./ulid-pattern.mjs";

const RESPONSE_ERROR = 1;
const RESPONSE_FILE = 15;
const FILE_NAME = 1;
const FILE_CONTENT = 15;

function readVarint(buffer, position) {
  let value = 0;
  let shift = 0;
  for (;;) {
    if (position >= buffer.length) throw new Error("protobuf: обрыв varint");
    const byte = buffer[position++];
    value += (byte & 0x7f) * 2 ** shift;
    if ((byte & 0x80) === 0) return [value, position];
    shift += 7;
    if (shift > 63) throw new Error("protobuf: слишком длинный varint");
  }
}

function writeVarint(value) {
  const bytes = [];
  let rest = value;
  while (rest >= 0x80) {
    bytes.push((rest % 0x80) | 0x80);
    rest = Math.floor(rest / 0x80);
  }
  bytes.push(rest);
  return Buffer.from(bytes);
}

/** Делит сообщение на поля; `raw` — байты поля целиком, `value` — тело LEN-поля. */
export function splitFields(buffer) {
  const fields = [];
  let position = 0;
  while (position < buffer.length) {
    const start = position;
    const [tag, afterTag] = readVarint(buffer, position);
    const number = Math.floor(tag / 8);
    const wire = tag % 8;
    position = afterTag;
    let value;
    if (wire === 0) {
      position = readVarint(buffer, position)[1];
    } else if (wire === 1) {
      position += 8;
    } else if (wire === 5) {
      position += 4;
    } else if (wire === 2) {
      const [length, afterLength] = readVarint(buffer, position);
      position = afterLength + length;
      if (position > buffer.length) throw new Error("protobuf: обрыв поля");
      value = buffer.subarray(afterLength, position);
    } else {
      throw new Error(`protobuf: тип провода ${wire} не поддерживается`);
    }
    if (position > buffer.length) throw new Error("protobuf: обрыв поля");
    fields.push({ number, wire, raw: buffer.subarray(start, position), value });
  }
  return fields;
}

function lengthDelimited(number, value) {
  return Buffer.concat([writeVarint(number * 8 + 2), writeVarint(value.length), value]);
}

/**
 * Применяет `rewrite` к содержимому файлов `*.json` в CodeGeneratorResponse.
 * Ответ с полем error возвращается без изменений.
 * @returns {{ bytes: Buffer, rewritten: number }}
 */
export function rewriteJsonFiles(response, rewrite) {
  const fields = splitFields(response);
  if (fields.some((field) => field.number === RESPONSE_ERROR)) {
    return { bytes: response, rewritten: 0 };
  }

  let rewritten = 0;
  const parts = fields.map((field) => {
    if (field.number !== RESPONSE_FILE || field.wire !== 2) return field.raw;

    const inner = splitFields(field.value);
    const name = inner.find((item) => item.number === FILE_NAME && item.wire === 2);
    const content = inner.filter((item) => item.number === FILE_CONTENT && item.wire === 2);
    if (!name || !name.value.toString("utf8").endsWith(".json")) return field.raw;
    if (content.length !== 1) {
      throw new Error(`файл ${name.value.toString("utf8")}: ожидалось одно поле content`);
    }

    const replaced = Buffer.from(rewrite(content[0].value.toString("utf8")), "utf8");
    rewritten += 1;
    const body = Buffer.concat(
      inner.map((item) => (item === content[0] ? lengthDelimited(FILE_CONTENT, replaced) : item.raw)),
    );
    return lengthDelimited(RESPONSE_FILE, body);
  });
  return { bytes: Buffer.concat(parts), rewritten };
}

function parseArguments(argv) {
  const separator = argv.indexOf("--");
  const rules = argv.slice(0, separator === -1 ? argv.length : separator).find((arg) => arg.startsWith("--rules="));
  const inner = separator === -1 ? [] : argv.slice(separator + 1);
  if (!rules || inner.length === 0) {
    throw new Error("использование: ulid-pattern-plugin.mjs --rules=<rules.proto> -- <плагин> [аргументы]");
  }
  return { rulesPath: rules.slice("--rules=".length), inner };
}

function readStdin() {
  return new Promise((resolve, reject) => {
    const chunks = [];
    process.stdin.on("data", (chunk) => chunks.push(chunk));
    process.stdin.on("end", () => resolve(Buffer.concat(chunks)));
    process.stdin.on("error", reject);
  });
}

function runInner(command, args, request) {
  return new Promise((resolve, reject) => {
    const child = spawn(command, args, { stdio: ["pipe", "pipe", "inherit"] });
    const chunks = [];
    child.on("error", reject);
    child.stdout.on("data", (chunk) => chunks.push(chunk));
    child.on("close", (code, signal) => {
      if (code === 0) resolve(Buffer.concat(chunks));
      else reject(new Error(`внутренний плагин ${command} завершился с кодом ${code ?? signal}`));
    });
    child.stdin.on("error", () => {});
    child.stdin.end(request);
  });
}

export async function main(argv) {
  const { rulesPath, inner } = parseArguments(argv);
  const rule = readUlidRule(fs.readFileSync(rulesPath, "utf8"));
  const response = await runInner(inner[0], inner.slice(1), await readStdin());
  const { bytes, rewritten } = rewriteJsonFiles(response, (text) => publishUlidPattern(text, rule).text);
  if (rewritten === 0 && !splitFields(response).some((field) => field.number === RESPONSE_ERROR)) {
    throw new Error("внутренний плагин не вернул ни одного .json-файла для публикации ULID pattern");
  }
  await new Promise((resolve, reject) => process.stdout.write(bytes, (error) => (error ? reject(error) : resolve())));
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  main(process.argv.slice(2)).catch((error) => {
    process.stderr.write(`ulid-pattern-plugin: ${error.message}\n`);
    process.exitCode = 1;
  });
}
