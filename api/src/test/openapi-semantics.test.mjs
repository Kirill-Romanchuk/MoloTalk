// Сверка публичного OpenAPI с правилами proto и с runtime-проверкой образцами.
//
// Источник правил — `.proto`-текст (сканер в openapi-support.mjs), источник
// вердикта runtime — Go protovalidate (backend/.../openapi-samples_test.go по
// той же таблице образцов). Здесь таблица проходит через опубликованную схему.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import test from "node:test";

import { evaluate, expandRepeats, fieldKind, isNullable, scanProto } from "./openapi-support.mjs";

const apiDir = path.resolve(import.meta.dirname, "../..");
const openAPI = JSON.parse(fs.readFileSync(path.join(apiDir, "gen/openapi/public.json"), "utf8"));
const schemas = openAPI.components.schemas;
const { messages, enums } = scanProto(path.join(apiDir, "proto/molotalk/v1"));
const enumNames = new Set(enums);
const ULID_PATTERN = "^[0-7][0-9A-HJKMNP-TV-Z]{25}$";
const samplesPath = path.resolve(apiDir, "../backend/internal/platform/rpc/testdata/openapi-samples.json");

function propertyChecks(message, field) {
  const problems = [];
  const node = schemas[message.fullName]?.properties?.[field.json];
  const at = `${message.name}.${field.json}`;
  if (!node) return [`${at}: нет свойства в схеме`];

  const kind = fieldKind(field, enumNames);
  const expect = (name, actual, expected) => {
    if (JSON.stringify(actual) !== JSON.stringify(expected)) {
      problems.push(`${at}: ${name} = ${JSON.stringify(actual)}, по proto ожидалось ${JSON.stringify(expected)}`);
    }
  };

  // Nullable публикуется ровно для `optional`; повторяющиеся поля и map — не nullable.
  expect("nullable", isNullable(node), field.optional);

  const target = field.repeated ? node.items : node;
  if (field.repeated) {
    expect("type", node.type, "array");
    expect("minItems", node.minItems, field.minItems);
    expect("maxItems", node.maxItems, field.maxItems);
  } else {
    expect("minItems/maxItems", [node.minItems, node.maxItems], [undefined, undefined]);
  }
  if (field.map) return problems;

  // ULID: pattern у узла (scalar/optional) или у items (repeated), и нигде больше.
  const ulidNode = field.ulid ? target : undefined;
  if (field.ulid) {
    expect("pattern ULID", target.pattern, ULID_PATTERN);
    expect("маркер ULID в description", target.description?.includes("molotalk.v1.ulid"), true);
    if (field.repeated) expect("pattern не на массиве", node.pattern, undefined);
  } else if (field.pattern !== undefined) {
    expect("pattern", target.pattern, field.pattern);
  } else {
    expect("pattern", target.pattern, undefined);
  }

  if (kind === "string") {
    expect("minLength", target.minLength, field.minLen);
    expect("maxLength", target.maxLength, field.maxLen);
    if (!field.repeated) {
      assert.ok(node.type === "string" || (Array.isArray(node.type) && node.type.includes("string")), at);
    }
  }
  if (kind === "int32") {
    expect("format", target.format, "int32");
    expect("minimum", target.minimum, field.gte);
    expect("maximum", target.maximum, field.lte);
    expect("integer", [].concat(target.type).filter((type) => type !== "null"), ["integer"]);
  }
  if (kind === "enum" || kind === "message") {
    expect("not (нулевой enum)", node.not !== undefined, field.notZeroEnum);
  }
  void ulidNode;
  return problems;
}

test("every public message and enum has a schema and no schema is unexplained", () => {
  const expected = new Set([...messages.map((message) => message.fullName), ...enums]);
  const actual = new Set(Object.keys(schemas).filter((name) => name.startsWith("molotalk.v1.")));
  assert.deepEqual([...expected].filter((name) => !actual.has(name)), [], "missing schemas");
  assert.deepEqual([...actual].filter((name) => !expected.has(name)), [], "unexpected schemas");
  assert.equal(messages.flatMap((message) => message.fields).filter((field) => field.ulid).length, 62);
});

test("OpenAPI constraints and nullable match the proto rules for every field", () => {
  const problems = messages.flatMap((message) => message.fields.flatMap((field) => propertyChecks(message, field)));
  assert.deepEqual(problems, []);
});

test("ULID is published in all three shapes: required, optional and repeated", () => {
  const shapes = {
    required: schemas["molotalk.v1.GetChatRequest"].properties.chatId,
    optional: schemas["molotalk.v1.GetMessagesRequest"].properties.fromMessageId,
    repeated: schemas["molotalk.v1.SendMessageRequest"].properties.attachmentIds,
  };
  assert.equal(shapes.required.type, "string");
  assert.equal(shapes.required.pattern, ULID_PATTERN);
  assert.deepEqual(shapes.optional.type, ["string", "null"]);
  assert.equal(shapes.optional.pattern, ULID_PATTERN);
  assert.equal(shapes.repeated.type, "array");
  assert.equal(shapes.repeated.items.pattern, ULID_PATTERN);
  assert.equal(shapes.repeated.pattern, undefined);
  assert.equal(shapes.repeated.maxItems, 5);
});

test("limits match the runtime: 4096 characters of text and int32 ranges", () => {
  for (const name of ["SendMessageRequest", "EditMessageRequest", "Message"]) {
    assert.equal(schemas[`molotalk.v1.${name}`].properties.text.maxLength, 4096, name);
  }
  for (const name of ["PrepareUploadRequest", "Attachment"]) {
    const size = schemas[`molotalk.v1.${name}`].properties.sizeBytes;
    assert.deepEqual([size.type, size.format, size.minimum, size.maximum], ["integer", "int32", 0, 20_971_520], name);
  }
  const int32Fields = messages.flatMap((message) => message.fields.map((field) => [message, field]))
    .filter(([, field]) => fieldKind(field, enumNames) === "int32");
  assert.ok(int32Fields.length >= 10);
  for (const [message, field] of int32Fields) {
    assert.equal(schemas[message.fullName].properties[field.json].format, "int32", `${message.name}.${field.name}`);
  }
});

test("required lists only REQUIRED arrays and required messages; scalars stay runtime-checked", () => {
  const problems = [];
  const runtimeRequiredScalars = [];
  for (const message of messages) {
    const expected = message.fields.filter((field) => field.fieldBehaviorRequired || field.requiredRule).map((field) => field.json);
    const actual = schemas[message.fullName].required ?? [];
    // `required` внутри oneOf-проверок (not/anyOf) относится к CEL-правилу, а не к полям.
    if (JSON.stringify([...actual].sort()) !== JSON.stringify([...expected].sort())) {
      problems.push(`${message.name}: required ${JSON.stringify(actual)}, ожидалось ${JSON.stringify(expected)}`);
    }
    for (const field of message.fields) {
      const kind = fieldKind(field, enumNames);
      const rejectsDefault = field.ulid || (field.minLen ?? 0) > 0 || (field.gte ?? 0) > 0 || field.notZeroEnum;
      if (!field.optional && !field.repeated && kind !== "message" && rejectsDefault) {
        runtimeRequiredScalars.push(`${message.name}.${field.json}`);
      }
    }
  }
  assert.deepEqual(problems, []);
  // Скаляры, которые runtime не принимает со значением по умолчанию, отсутствуют в `required`.
  assert.ok(runtimeRequiredScalars.length > 30, "documented gap is non-empty");
  for (const name of runtimeRequiredScalars) {
    const [message, property] = name.split(".");
    assert.ok(!(schemas[`molotalk.v1.${message}`].required ?? []).includes(property), name);
  }
});

test("security semantics, error responses and the public path set are preserved", () => {
  assert.deepEqual(openAPI.security, [{ bearerAuth: [] }]);
  assert.equal(openAPI.components.securitySchemes.bearerAuth.scheme, "bearer");
  const paths = Object.entries(openAPI.paths);
  assert.equal(paths.length, 29);
  for (const [procedure, item] of paths) {
    assert.ok(procedure.startsWith("/molotalk.v1."), procedure);
    assert.ok(!procedure.includes("Internal") && !procedure.includes("molotalk.internal"), procedure);
    const open = ["Register", "Login", "RefreshToken"].some((method) => procedure.endsWith(`/${method}`));
    assert.deepEqual(item.post.security, open ? [] : undefined, procedure);
    // Операции из base-файла (security: []) сейчас приходят без `responses`: это прежнее
    // состояние golden, оно вне карточки R06 и здесь не закрепляется.
    if (!open) {
      assert.ok(item.post.responses.default, `${procedure}: общий ответ с ошибкой`);
      assert.ok(item.post.responses["200"], `${procedure}: успешный ответ`);
    }
  }
  for (const internal of ["IntrospectSession", "CheckChatAccess", "GetUserChatIds", "Heartbeat", "Disconnect"]) {
    assert.ok(!paths.some(([procedure]) => procedure.endsWith(`/${internal}`)), internal);
  }
  assert.ok(openAPI.components.schemas["connect.error"]);
  assert.ok(openAPI.components.schemas["connect.error_details.Any"]);
});

const samples = JSON.parse(fs.readFileSync(samplesPath, "utf8"));

test("sample table is well formed and covers every documented situation", () => {
  assert.ok(samples.cases.length >= 60);
  const names = new Set();
  for (const sample of samples.cases) {
    assert.ok(!names.has(sample.name), `duplicate ${sample.name}`);
    names.add(sample.name);
    assert.equal(typeof sample.runtime, "boolean", sample.name);
    assert.equal(typeof sample.schema, "boolean", sample.name);
    assert.ok(schemas[sample.message], `${sample.name}: нет схемы ${sample.message}`);
    if (sample.runtime !== sample.schema) assert.ok(sample.note, `${sample.name}: расхождение без пояснения`);
  }
  const joined = samples.cases.map((sample) => sample.name).join("\n");
  for (const topic of [
    "ulid required", "ulid optional", "ulid repeated", "text 4096", "text 4097", "sizeBytes", "limit",
    "attachmentIds 6", "attachmentIds empty", "optional absent", "optional null", "response",
  ]) {
    assert.ok(joined.includes(topic), `в таблице нет образца «${topic}»`);
  }
});

test("the published schema gives the verdict recorded in the table for every sample", () => {
  const mismatches = [];
  for (const sample of samples.cases) {
    const problems = evaluate(openAPI, schemas[sample.message], expandRepeats(sample.json));
    if ((problems.length === 0) !== sample.schema) {
      mismatches.push(`${sample.name}: схема ${problems.length === 0 ? "приняла" : "отвергла"} (${problems[0] ?? "-"})`);
    }
  }
  assert.deepEqual(mismatches, []);
});

test("every divergence between schema and runtime is listed explicitly", () => {
  const divergent = samples.cases.filter((sample) => sample.runtime !== sample.schema);
  assert.ok(divergent.length > 0);
  for (const sample of divergent) assert.ok(sample.note.length > 10, sample.name);
});
