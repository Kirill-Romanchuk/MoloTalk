// JSON, который собирает сгенерированный TypeScript-клиент, проходит
// опубликованную схему; невалидный ULID схема отвергает на стороне клиента.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import test from "node:test";

import { create, toJson } from "@bufbuild/protobuf";

import { SendMessageRequestSchema } from "../gen/molotalk/v1/chat_pb.ts";
import { PrepareUploadRequestSchema } from "../gen/molotalk/v1/media_pb.ts";
import { evaluate } from "./openapi-support.mjs";

const openAPI = JSON.parse(fs.readFileSync(path.resolve(import.meta.dirname, "../../gen/openapi/public.json"), "utf8"));
const check = (schema, json) => evaluate(openAPI, openAPI.components.schemas[schema.typeName], json);
const ULID = "01ARZ3NDEKTSV4RRFFQ69G5FA1";

test("TypeScript client JSON for ULID fields satisfies the published schema", () => {
  const message = create(SendMessageRequestSchema, {
    chatId: ULID,
    clientMessageId: ULID,
    text: "привет",
    attachmentIds: [ULID, "7ZZZZZZZZZZZZZZZZZZZZZZZZZ"],
  });
  assert.deepEqual(check(SendMessageRequestSchema, toJson(SendMessageRequestSchema, message)), []);

  const withoutOptional = create(SendMessageRequestSchema, { chatId: ULID, clientMessageId: ULID });
  assert.deepEqual(check(SendMessageRequestSchema, toJson(SendMessageRequestSchema, withoutOptional)), []);
});

test("the published schema rejects what the TypeScript client would send with a bad ULID", () => {
  for (const bad of ["", "01ARZ3NDEKTSV4RRFFQ69G5FAI", "81ARZ3NDEKTSV4RRFFQ69G5FA1", ULID.toLowerCase()]) {
    const message = create(SendMessageRequestSchema, { chatId: bad, clientMessageId: ULID, attachmentIds: [ULID, bad] });
    const problems = check(SendMessageRequestSchema, toJson(SendMessageRequestSchema, message));
    assert.ok(problems.some((problem) => problem.includes("attachmentIds[1]")), JSON.stringify(bad));
  }
});

test("TypeScript int32 JSON at the size boundaries matches the schema", () => {
  const base = { purpose: 2, filename: "photo.png", contentType: "image/png" };
  for (const [sizeBytes, valid] of [[0, true], [20_971_520, true], [20_971_521, false]]) {
    const json = toJson(PrepareUploadRequestSchema, create(PrepareUploadRequestSchema, { ...base, sizeBytes }));
    assert.equal(check(PrepareUploadRequestSchema, json).length === 0, valid, String(sizeBytes));
  }
});
