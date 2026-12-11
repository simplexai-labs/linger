import { expect, it } from "vitest";
import { githubCommandDefinitions } from "./connector-github.js";
import { parseArguments } from "./command-input.js";
import type { CommandInputReader } from "./command-definition.js";

const reader: CommandInputReader = {
  cwd: "/workspace",
  localPath: (value) => value,
  text: async () => {
    throw new Error("Unexpected file read");
  },
  json: async () => {
    throw new Error("Unexpected file read");
  },
};

it.each([
  ["repo", "mona-cat_octo/notes", undefined],
  ["read", "mona-cat_octo/notes#42", 42],
  ["read", "https://github.com/mona-cat_octo/notes/pull/42", 42],
])(
  "accepts a managed user's repository for github %s",
  async (action, target, number) => {
    const command = githubCommandDefinitions.find(
      (entry) => entry.command[1] === action,
    )!;
    expect(
      await command.normalize(
        parseArguments([String(target)], command.options),
        reader,
      ),
    ).toMatchObject({
      input: {
        owner: "mona-cat_octo",
        repo: "notes",
        ...(number === undefined ? {} : { number }),
      },
    });
  },
);

it.each(["mona%2Fcat/notes", "mona cat/notes", "mona@cat/notes"])(
  "still rejects invalid owner characters in %s",
  async (target) => {
    const command = githubCommandDefinitions.find(
      (entry) => entry.command[1] === "repo",
    )!;
    await expect(
      command.normalize(parseArguments([target], command.options), reader),
    ).rejects.toThrow("owner or name is invalid");
  },
);
