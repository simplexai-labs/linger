import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { afterEach, expect, it } from "vitest";
import { readExactHostFile } from "./host-file-reader.js";
import { packContextSkillFolder } from "./context-skill-folder-packer.js";

const roots: string[] = [];
afterEach(async () => {
  await Promise.all(
    roots.splice(0).map((root) => rm(root, { recursive: true, force: true })),
  );
});
async function fixture() {
  const root = await mkdtemp(path.join(os.tmpdir(), "contained-dot-path-"));
  roots.push(root);
  return root;
}

it.each(["..notes.md", "..drafts/result.md"])(
  "reads a contained path beginning with two dots: %s",
  async (relativePath) => {
    const root = await fixture();
    await mkdir(path.dirname(path.join(root, relativePath)), {
      recursive: true,
    });
    await writeFile(
      path.join(root, relativePath),
      "kept inside the playground",
    );
    const result = await readExactHostFile(
      root,
      relativePath,
      1024,
      new AbortController().signal,
    );
    expect(Buffer.from(result.content).toString()).toBe(
      "kept inside the playground",
    );
  },
);

it("packs an ordinary Skill folder whose name starts with two dots", async () => {
  const root = await fixture();
  const folder = "..review";
  await mkdir(path.join(root, folder));
  await writeFile(
    path.join(root, folder, "SKILL.md"),
    "---\nname: review\ndescription: Review changes\n---\n\n# Review\n",
  );
  const packed = await packContextSkillFolder({
    playgroundRootPath: root,
    folderPath: folder,
    signal: new AbortController().signal,
  });
  expect(packed).toMatchObject({ packageName: "review", fileCount: 1 });
});

it("still rejects an actual parent-directory escape", async () => {
  const root = await fixture();
  const playground = path.join(root, "playground");
  await mkdir(playground);
  await writeFile(path.join(root, "outside.md"), "outside");
  await expect(
    readExactHostFile(
      playground,
      "../outside.md",
      1024,
      new AbortController().signal,
    ),
  ).rejects.toThrow();
});
