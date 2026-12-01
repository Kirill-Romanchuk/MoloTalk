// Публикация ULID-ограничения в OpenAPI.
//
// Правило `molotalk.v1.ulid` — предопределённое CEL-правило protovalidate.
// Генератор OpenAPI не превращает CEL в схему и оставляет в `description`
// служебный маркер `molotalk.v1.ulid = true // must be a ULID`. Модуль берёт
// регулярное выражение из единственного источника — `rules.proto` — и
// добавляет `pattern` перед каждой строкой `description` с этим маркером.
//
// Это не транслятор CEL: распознаётся одна закреплённая форма
// `!rule || this.matches('<regex>')`, всё остальное — ошибка.
//
// JSON правится как текст, а не разбирается и пишется заново: `JSON.stringify`
// переставляет числовые ключи ("200" перед "default") и не воспроизводит
// `\u003c` Go-кодировщика, поэтому golden изменился бы целиком.

const RULE_PATTERN =
  /\bid:\s*"([^"\\]+)"\s*message:\s*"([^"\\]+)"\s*expression:\s*"!rule \|\| this\.matches\('([^'"\\]+)'\)"/g;

const DESCRIPTION_LINE = /^(\s*)"description":\s*("(?:[^"\\]|\\.)*")(,?)\s*$/;

/**
 * Читает правило ULID из текста rules.proto.
 * @param {string} rulesProto
 * @returns {{ id: string, message: string, pattern: string, marker: string }}
 */
export function readUlidRule(rulesProto) {
  const found = [...rulesProto.matchAll(RULE_PATTERN)];
  if (found.length !== 1) {
    throw new Error(
      `rules.proto: ожидалось ровно одно CEL-правило вида ` +
        `id/message/expression "!rule || this.matches('<regex>')", найдено ${found.length}`,
    );
  }
  const [, id, message, pattern] = found[0];
  if (id !== "molotalk.v1.ulid") {
    throw new Error(`rules.proto: ожидался id molotalk.v1.ulid, найден ${id}`);
  }
  try {
    new RegExp(pattern, "u");
  } catch (error) {
    throw new Error(`rules.proto: regex ULID не разбирается как ECMA-262: ${error.message}`);
  }
  return { id, message, pattern, marker: `${id} = true // ${message}\n` };
}

function* nodes(value) {
  if (Array.isArray(value)) {
    for (const item of value) yield* nodes(item);
  } else if (value !== null && typeof value === "object") {
    yield value;
    for (const item of Object.values(value)) yield* nodes(item);
  }
}

function markedNodes(document, rule) {
  return [...nodes(document)].filter(
    (node) => typeof node.description === "string" && node.description.includes(rule.id),
  );
}

/**
 * Добавляет `pattern` в узлы схемы, помеченные плагином правилом ULID.
 * @param {string} jsonText OpenAPI JSON от плагина
 * @param {{ id: string, pattern: string, marker: string }} rule
 * @returns {{ text: string, count: number }}
 */
export function publishUlidPattern(jsonText, rule) {
  const before = markedNodes(JSON.parse(jsonText), rule);
  if (before.length === 0) {
    throw new Error(
      `OpenAPI не содержит узлов с маркером ${rule.id}: плагин изменил разметку или правило не применено`,
    );
  }
  for (const node of before) {
    if (Object.hasOwn(node, "pattern")) {
      throw new Error(
        `узел с маркером ${rule.id} уже имеет pattern: плагин публикует правило сам, обёртка больше не нужна`,
      );
    }
  }

  const patternValue = JSON.stringify(rule.pattern);
  const lines = jsonText.split("\n");
  const output = [];
  let count = 0;
  for (const line of lines) {
    const match = DESCRIPTION_LINE.exec(line);
    if (match && JSON.parse(match[2]).includes(rule.id)) {
      if (!JSON.parse(match[2]).includes(rule.marker)) {
        throw new Error(`неизвестная разметка правила ${rule.id} в description: ${match[2]}`);
      }
      output.push(`${match[1]}"pattern": ${patternValue},`);
      count += 1;
    }
    output.push(line);
  }

  const text = output.join("\n");
  const after = markedNodes(JSON.parse(text), rule);
  if (count !== before.length || after.length !== before.length) {
    throw new Error(
      `размеченных узлов ${before.length}, вставлено pattern ${count}: ` +
        `OpenAPI должен быть разложен по строкам, как пишет плагин`,
    );
  }
  for (const node of after) {
    if (node.pattern !== rule.pattern) {
      throw new Error(`pattern вставлен не в тот узел или искажён: ${JSON.stringify(node)}`);
    }
  }
  return { text, count };
}
