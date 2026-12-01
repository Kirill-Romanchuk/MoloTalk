// Вспомогательный код тестов семантики OpenAPI: сканер правил proto и
// вычислитель ограниченного набора ключевых слов JSON Schema.
//
// Это тестовый код, а не часть генерации: он не переводит CEL и не заменяет
// protovalidate. Сканер читает только формы, которые встречаются в публичных
// proto, и падает на всём остальном (вложенные сообщения, group, extend).
import fs from "node:fs";
import path from "node:path";

const SCALARS = new Set([
  "string", "bool", "bytes", "int32", "int64", "uint32", "uint64", "sint32", "sint64",
  "fixed32", "fixed64", "sfixed32", "sfixed64", "float", "double",
]);

function stripComments(source) {
  let output = "";
  let quote = "";
  for (let index = 0; index < source.length; index += 1) {
    const char = source[index];
    if (quote) {
      output += char;
      if (char === "\\") output += source[++index];
      else if (char === quote) quote = "";
    } else if (char === '"' || char === "'") {
      quote = char;
      output += char;
    } else if (char === "/" && source[index + 1] === "/") {
      while (index < source.length && source[index] !== "\n") index += 1;
      output += "\n";
    } else if (char === "/" && source[index + 1] === "*") {
      index = source.indexOf("*/", index + 2) + 1;
    } else {
      output += char;
    }
  }
  return output;
}

/** Делит тело на операторы: простые (до `;`) и блоки (`message`, `oneof`, `enum`, ...). */
function statements(body) {
  const result = [];
  let index = 0;
  while (index < body.length) {
    while (index < body.length && /\s/.test(body[index])) index += 1;
    if (index >= body.length) break;
    const start = index;
    let quote = "";
    let depth = 0;
    for (; index < body.length; index += 1) {
      const char = body[index];
      if (quote) {
        if (char === "\\") index += 1;
        else if (char === quote) quote = "";
        continue;
      }
      if (char === '"' || char === "'") quote = char;
      else if (char === "{" && depth === 0 && /^(message|oneof|enum|extend|service|group)\b/.test(body.slice(start, index).trim())) {
        const open = index;
        let braces = 0;
        for (; index < body.length; index += 1) {
          if (body[index] === '"') {
            index += 1;
            while (body[index] !== '"') index += body[index] === "\\" ? 2 : 1;
          } else if (body[index] === "{") braces += 1;
          else if (body[index] === "}" && --braces === 0) break;
        }
        result.push({ block: true, head: body.slice(start, open).trim(), body: body.slice(open + 1, index) });
        index += 1;
        break;
      } else if ("{[(".includes(char)) depth += 1;
      else if ("}])".includes(char)) depth -= 1;
      else if (char === ";" && depth === 0) {
        result.push({ block: false, text: body.slice(start, index).replace(/\s+/g, " ").trim() });
        index += 1;
        break;
      }
    }
  }
  return result;
}

const FIELD = /^(optional |repeated )?(map ?<[^>]+>|[A-Za-z_][\w.]*) ([A-Za-z_]\w*) ?= ?(\d+) ?(?:\[(.*)\])?$/s;

function unescapeProtoString(text) {
  return text.replace(/\\(x[0-9a-fA-F]{1,2}|[0-7]{1,3}|.)/g, (_, escape) => {
    if (escape[0] === "x") return String.fromCharCode(Number.parseInt(escape.slice(1), 16));
    if (/^[0-7]/.test(escape)) return String.fromCharCode(Number.parseInt(escape, 8));
    return { n: "\n", t: "\t", r: "\r" }[escape] ?? escape;
  });
}

function number(options, key) {
  const match = new RegExp(`\\b${key}\\s*[:=]\\s*(-?\\d+)\\b`).exec(options);
  return match ? Number(match[1]) : undefined;
}

function ruleFacts(options = "") {
  const pattern = /\bpattern\s*[:=]\s*"((?:[^"\\]|\\.)*)"/.exec(options);
  return {
    ulid: /molotalk\.v1\.ulid/.test(options),
    fieldBehaviorRequired: /\(google\.api\.field_behavior\)\s*=\s*REQUIRED/.test(options),
    requiredRule: /\(buf\.validate\.field\)\.required\s*=\s*true/.test(options),
    minLen: number(options, "min_len"),
    maxLen: number(options, "max_len"),
    gte: number(options, "gte"),
    lte: number(options, "lte"),
    minItems: number(options, "min_items"),
    maxItems: number(options, "max_items"),
    pattern: pattern ? unescapeProtoString(pattern[1]) : undefined,
    notZeroEnum: /\bnot_in\s*:\s*\[\s*0\s*\]/.test(options),
  };
}

function jsonName(name) {
  return name.replace(/_([a-zA-Z0-9])/g, (_, char) => char.toUpperCase());
}

function parseFields(body, message, oneof) {
  const fields = [];
  for (const statement of statements(body)) {
    if (statement.block) {
      if (statement.head.startsWith("oneof ")) {
        fields.push(...parseFields(statement.body, message, statement.head.slice(6).trim()));
        continue;
      }
      throw new Error(`${message}: вложенный блок "${statement.head}" не поддерживается сканером`);
    }
    if (/^(option|reserved)\b/.test(statement.text)) continue;
    const match = FIELD.exec(statement.text);
    if (!match) throw new Error(`${message}: не удалось разобрать поле: ${statement.text}`);
    const [, modifier = "", type, name, fieldNumber, options] = match;
    fields.push({
      name,
      json: jsonName(name),
      number: Number(fieldNumber),
      type: type.replace(/\s+/g, ""),
      optional: modifier.trim() === "optional",
      repeated: modifier.trim() === "repeated",
      map: type.startsWith("map"),
      oneof,
      ...ruleFacts(options),
    });
  }
  return fields;
}

/** Читает сообщения и enum из всех `*.proto` каталога. */
export function scanProto(directory) {
  const messages = [];
  const enums = [];
  for (const file of fs.readdirSync(directory).filter((name) => name.endsWith(".proto")).sort()) {
    const source = stripComments(fs.readFileSync(path.join(directory, file), "utf8"));
    const pkg = /\bpackage\s+([\w.]+)\s*;/.exec(source)?.[1];
    for (const statement of statements(source)) {
      if (!statement.block) continue;
      if (statement.head.startsWith("message ")) {
        const name = statement.head.slice(8).trim();
        messages.push({ file, fullName: `${pkg}.${name}`, name, fields: parseFields(statement.body, name) });
      } else if (statement.head.startsWith("enum ")) {
        enums.push(`${pkg}.${statement.head.slice(5).trim()}`);
      }
    }
  }
  return { messages, enums };
}

export function fieldKind(field, enumNames, pkg = "molotalk.v1") {
  if (field.map) return "map";
  if (SCALARS.has(field.type)) return field.type;
  const qualified = field.type.includes(".") ? field.type : `${pkg}.${field.type}`;
  return enumNames.has(qualified) ? "enum" : "message";
}

/** Узел допускает null: `type` содержит null либо одна из ветвей oneOf/anyOf — null. */
export function isNullable(node) {
  if (Array.isArray(node.type) && node.type.includes("null")) return true;
  return [...(node.oneOf ?? []), ...(node.anyOf ?? [])].some((branch) => branch.type === "null");
}

const KEYWORDS = new Set([
  "$ref", "additionalProperties", "allOf", "anyOf", "const", "description", "enum", "examples", "format",
  "items", "maxItems", "maxLength", "maximum", "minItems", "minLength", "minimum", "not", "oneOf",
  "pattern", "properties", "required", "title", "type",
]);
const INT32 = { min: -(2 ** 31), max: 2 ** 31 - 1 };

function typeMatches(type, value) {
  if (type === "null") return value === null;
  if (type === "string") return typeof value === "string";
  if (type === "boolean") return typeof value === "boolean";
  if (type === "integer") return Number.isInteger(value);
  if (type === "number") return typeof value === "number";
  if (type === "array") return Array.isArray(value);
  if (type === "object") return value !== null && typeof value === "object" && !Array.isArray(value);
  throw new Error(`неизвестный type ${type}`);
}

/**
 * Проверяет значение по узлу схемы. Поддержаны только ключевые слова из
 * `KEYWORDS`: любое другое — ошибка теста, а не молчаливое «допустимо».
 * @returns {string[]} список нарушений, пустой для допустимого значения
 */
export function evaluate(document, node, value, at = "$") {
  for (const keyword of Object.keys(node)) {
    if (!KEYWORDS.has(keyword)) throw new Error(`${at}: вычислитель не поддерживает ключевое слово ${keyword}`);
  }
  const problems = [];
  const fail = (message) => problems.push(`${at}: ${message}`);

  if (node.$ref) {
    const name = node.$ref.replace("#/components/schemas/", "");
    const target = document.components.schemas[name];
    if (!target) throw new Error(`${at}: нет схемы ${node.$ref}`);
    problems.push(...evaluate(document, target, value, at));
  }
  if (node.type !== undefined) {
    const types = [].concat(node.type);
    if (!types.some((type) => typeMatches(type, value))) fail(`тип ${JSON.stringify(value)} не из ${types}`);
  }
  if (node.enum && !node.enum.includes(value)) fail(`${JSON.stringify(value)} не из enum`);
  if (node.const !== undefined && node.const !== value) fail("не равно const");
  if (node.not && evaluate(document, node.not, value, at).length === 0) fail("попало под not");
  if (node.allOf && node.allOf.some((branch) => evaluate(document, branch, value, at).length > 0)) fail("allOf");
  if (node.anyOf && node.anyOf.every((branch) => evaluate(document, branch, value, at).length > 0)) fail("anyOf");
  if (node.oneOf) {
    const matched = node.oneOf.filter((branch) => evaluate(document, branch, value, at).length === 0).length;
    if (matched !== 1) fail(`oneOf: подошло ${matched}`);
  }

  if (typeof value === "string") {
    const length = [...value].length;
    if (node.maxLength !== undefined && length > node.maxLength) fail(`длина ${length} > ${node.maxLength}`);
    if (node.minLength !== undefined && length < node.minLength) fail(`длина ${length} < ${node.minLength}`);
    if (node.pattern !== undefined && !new RegExp(node.pattern, "u").test(value)) fail(`не соответствует pattern`);
  }
  if (typeof value === "number") {
    if (node.minimum !== undefined && value < node.minimum) fail(`${value} < ${node.minimum}`);
    if (node.maximum !== undefined && value > node.maximum) fail(`${value} > ${node.maximum}`);
    if (node.format === "int32" && (value < INT32.min || value > INT32.max)) fail(`${value} вне int32`);
    if (node.format !== undefined && !["int32", "date-time"].includes(node.format)) {
      throw new Error(`${at}: неизвестный format ${node.format}`);
    }
  }
  if (Array.isArray(value)) {
    if (node.maxItems !== undefined && value.length > node.maxItems) fail(`элементов ${value.length} > ${node.maxItems}`);
    if (node.minItems !== undefined && value.length < node.minItems) fail(`элементов ${value.length} < ${node.minItems}`);
    if (node.items) value.forEach((item, index) => problems.push(...evaluate(document, node.items, item, `${at}[${index}]`)));
  }
  if (value !== null && typeof value === "object" && !Array.isArray(value)) {
    for (const key of node.required ?? []) {
      if (!Object.hasOwn(value, key)) fail(`нет обязательного ${key}`);
    }
    for (const [key, item] of Object.entries(value)) {
      const property = node.properties?.[key];
      if (property) problems.push(...evaluate(document, property, item, `${at}.${key}`));
      else if (node.additionalProperties === false) fail(`лишнее поле ${key}`);
      else if (typeof node.additionalProperties === "object") {
        problems.push(...evaluate(document, node.additionalProperties, item, `${at}.${key}`));
      }
    }
  }
  return problems;
}

/** Разворачивает `{ "$repeat": "a", "count": 4096 }` в строку (длинные значения образцов). */
export function expandRepeats(value) {
  if (Array.isArray(value)) return value.map(expandRepeats);
  if (value !== null && typeof value === "object") {
    if (typeof value.$repeat === "string") return value.$repeat.repeat(value.count);
    return Object.fromEntries(Object.entries(value).map(([key, item]) => [key, expandRepeats(item)]));
  }
  return value;
}
