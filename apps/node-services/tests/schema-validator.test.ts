import { execFile } from "node:child_process";
import { promisify } from "node:util";
import { expect, it } from "vitest";
import { packageRoot } from "../src/paths.js";
import { createSchemaValidator } from "../src/schema-validator.js";

it("reuses a live validator and preserves all validation errors after compiler rotation", () => {
  const compiler = createSchemaValidator({ allErrors: true });
  const schema = {
    type: "object",
    properties: { name: { type: "string" }, count: { type: "integer" } },
    required: ["name", "count"],
  };
  const validate = compiler.compile(schema);
  for (let index = 0; index < 128; index += 1)
    expect(
      compiler.compile({ type: "string", enum: [String(index)] })(
        String(index),
      ),
    ).toBe(true);
  expect(compiler.compile(schema)).toBe(validate);
  expect(validate({ name: "note", count: 1 })).toBe(true);
  expect(validate({ name: false, count: "one" })).toBe(false);
  expect(validate.errors).toHaveLength(2);
  expect(compiler.errorsText(validate.errors)).toContain("must be string");
  expect(compiler.errorsText(validate.errors)).toContain("must be integer");
});

it("releases transient model-output schemas after validation", async () => {
  const { stdout } = await promisify(execFile)(
    process.execPath,
    [
      "--expose-gc",
      "--import",
      "tsx",
      "--input-type=module",
      "--eval",
      `
      import { schemaProblem } from "./src/runtime-model-call.ts";
      const references = [];
      for (let index = 0; index < 256; index++) {
        const schema = {
          type: "object",
          properties: { source: { type: "string", enum: ["source-" + index] } },
          required: ["source"],
          additionalProperties: false,
        };
        references.push(new WeakRef(schema));
        if (schemaProblem(schema, { source: "source-" + index }))
          throw new Error("A valid source was rejected");
        if (!schemaProblem(schema, { source: "unknown" }))
          throw new Error("An unknown source was accepted");
      }
      await new Promise(setImmediate);
      global.gc();
      global.gc();
      console.log(references.filter((reference) => reference.deref()).length);
    `,
    ],
    { cwd: packageRoot, timeout: 10_000, maxBuffer: 64_000 },
  );
  expect(Number(stdout.trim())).toBeLessThan(128);
}, 15_000);
