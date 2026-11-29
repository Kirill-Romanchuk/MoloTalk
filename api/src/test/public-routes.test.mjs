import assert from "node:assert/strict";
import { readFile, readdir } from "node:fs/promises";
import test from "node:test";

const httpMethods = ["delete", "get", "head", "options", "patch", "post", "put", "trace"];

async function descriptorOperations() {
  const generated = new URL("../gen/molotalk/v1/", import.meta.url);
  const operations = new Set();
  for (const file of await readdir(generated)) {
    if (!file.endsWith("_pb.ts")) continue;
    const descriptors = await import(new URL(file, generated).href);
    for (const descriptor of Object.values(descriptors)) {
      if (descriptor.kind !== "service") continue;
      for (const method of descriptor.methods) {
        operations.add(`POST /${descriptor.typeName}/${method.name}`);
      }
    }
  }
  assert.ok(operations.size > 0, "public protobuf descriptors expose no RPC operations");
  return operations;
}

function compareOperations(protobuf, openAPI) {
  const operations = new Set();
  for (const [path, item] of Object.entries(openAPI.paths)) {
    for (const method of httpMethods) {
      if (Object.hasOwn(item, method)) operations.add(`${method.toUpperCase()} ${path}`);
    }
  }

  const problems = [
    ...[...protobuf].filter((operation) => !operations.has(operation))
      .map((operation) => `missing from public OpenAPI: ${operation}`),
    ...[...operations].filter((operation) => !protobuf.has(operation))
      .map((operation) => `unexpected in public OpenAPI: ${operation}`),
  ];
  assert.equal(problems.length, 0, problems.sort().join("\n"));
}

test("public OpenAPI publishes exactly the generated protobuf RPC operations", async () => {
  const openAPI = new URL("../../gen/openapi/public.json", import.meta.url);
  compareOperations(await descriptorOperations(), JSON.parse(await readFile(openAPI, "utf8")));
});

test("the public OpenAPI comparison reports incomplete, extra and wrong-method operations", () => {
  const path = "/molotalk.v1.TestService/Read";
  const other = "/molotalk.v1.TestService/Other";
  const protobuf = new Set([`POST ${path}`]);
  compareOperations(protobuf, { paths: { [path]: { post: {}, parameters: [] } } });

  for (const [paths, messages] of [
    [{}, [`missing from public OpenAPI: POST ${path}`]],
    [{ [path]: { post: {} }, [other]: { post: {} } }, [`unexpected in public OpenAPI: POST ${other}`]],
    [{ [path]: { get: {} } }, [
      `missing from public OpenAPI: POST ${path}`,
      `unexpected in public OpenAPI: GET ${path}`,
    ]],
  ]) {
    assert.throws(() => compareOperations(protobuf, { paths }), (error) =>
      messages.every((message) => error.message.includes(message)));
  }
});
