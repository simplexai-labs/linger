import { Ajv, type Options, type ValidateFunction } from "ajv";

// Ajv keeps both schema environments and generated-code scope values. Removing
// a schema from its cache alone does not release those scope references.
const SCHEMAS_PER_COMPILER = 64;

/** Reuses live schemas without retaining every transient model-output schema. */
export function createSchemaValidator(options: Options) {
  const validators = new WeakMap<object, ValidateFunction>();
  let compiler = new Ajv(options);
  let compiled = 0;
  return {
    compile(schema: object): ValidateFunction {
      const cached = validators.get(schema);
      if (cached) return cached;
      if (compiled >= SCHEMAS_PER_COMPILER) {
        compiler = new Ajv(options);
        compiled = 0;
      }
      // Failed compilations can retain schema state too.
      compiled += 1;
      const validate = compiler.compile(schema);
      validators.set(schema, validate);
      return validate;
    },
    errorsText(
      errors: Parameters<Ajv["errorsText"]>[0],
      options?: Parameters<Ajv["errorsText"]>[1],
    ): string {
      return compiler.errorsText(errors, options);
    },
  };
}
