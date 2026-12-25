import { describe, expect, it } from "vitest";

import {
  checkAgentsDocBudget,
  checkAppBoundaryRegistration,
  checkCrossAppSourceImports,
  checkDocCommandReferences,
  checkPublicDocsHygiene,
  checkSkillCatalogAndFrontmatter,
  runRepoRuleChecks,
} from "./check-repo-rules.mjs";

describe("checkDocCommandReferences", () => {
  const makefileText = [
    "FAST_CHECKS := check-docs check-web",
    "check-docs:",
    "\tnode scripts/check-doc-links.mjs",
    "check-web:",
    "\tpnpm --filter @linger/web test",
  ].join("\n");
  const packageScripts = {
    dev: "node scripts/dev.mjs",
    "contracts:verify": "node contracts/verify.mjs",
  };

  it("accepts valid make targets, pnpm scripts, sub-makes, and placeholders", () => {
    const violations = checkDocCommandReferences({
      makefileText,
      packageScripts,
      documents: [
        {
          file: "AGENTS.md",
          content: [
            "- `make check-docs`",
            "- `make check-web BASE=origin/main`",
            "- `make -C apps/teamhub test`",
            "- `make check-<app>`",
            "- `make check-web [SHARD=1/2]`",
            "- `pnpm dev` and `pnpm contracts:verify`",
            "- `pnpm install --frozen-lockfile` and `pnpm --filter @linger/web test`",
            "```sh",
            "make nonexistent-inside-fenced-code",
            "```",
          ].join("\n"),
        },
      ],
    });
    expect(violations).toEqual([]);
  });

  it("rejects unknown root make targets and pnpm scripts", () => {
    const violations = checkDocCommandReferences({
      makefileText,
      packageScripts,
      documents: [
        {
          file: "docs/guide.md",
          content: "Run `make check-phantom` and `pnpm phantom:run`.",
        },
      ],
    });
    expect(violations).toHaveLength(2);
    expect(violations[0]).toContain("doc-command-references");
    expect(violations[0]).toContain("check-phantom");
    expect(violations[1]).toContain("phantom:run");
  });
});

describe("checkCrossAppSourceImports", () => {
  const appPackages = {
    "@linger/web": "web",
    "@linger/desktop": "desktop",
    "@linger/node-services": "node-services",
  };

  it("allows intra-app imports, shared packages, comments, and static assets", () => {
    const violations = checkCrossAppSourceImports({
      appPackages,
      files: [
        {
          file: "apps/desktop/src/main/logos.ts",
          content: [
            "// import from '../../../web/src/internal.ts'",
            'import logo from "../../../web/src/features/logos/brand.svg";',
            'import { helper } from "@linger/service-kit";',
            'import { local } from "./local.js";',
          ].join("\n"),
        },
      ],
    });
    expect(violations).toEqual([]);
  });

  it("rejects relative and package imports across apps/* boundaries", () => {
    const violations = checkCrossAppSourceImports({
      appPackages,
      files: [
        {
          file: "apps/web/src/features/rooms/chat.ts",
          content: [
            'import { boot } from "../../../../node-services/src/main.ts";',
            'import { ipc } from "@linger/desktop/preload";',
          ].join("\n"),
        },
      ],
    });
    expect(violations).toHaveLength(2);
    expect(violations[0]).toContain("apps/node-services");
    expect(violations[1]).toContain("apps/desktop");
  });
});

describe("checkAppBoundaryRegistration", () => {
  const makefileText = [
    "FAST_CHECKS := check-web check-installer",
    "HEAVY_CHECKS := check-node-services",
    "check-web:",
    "\techo ok",
    "check-installer:",
    "\techo ok",
    "check-node-services:",
    "\techo ok",
  ].join("\n");
  const checkPlanText = [
    '{ target: "check-web", lane: "fast" }',
    '{ target: "check-installer", lane: "fast" }',
    '{ target: "check-node-services", lane: "heavy" }',
  ].join("\n");

  it("passes when every deployable app has AGENTS.md, Makefile lane, and check-plan entry", () => {
    expect(
      checkAppBoundaryRegistration({
        deployableApps: ["linger-installer", "node-services", "web"],
        agentsFiles: [
          "apps/linger-installer/AGENTS.md",
          "apps/node-services/AGENTS.md",
          "apps/web/AGENTS.md",
        ],
        makefileText,
        checkPlanText,
      }),
    ).toEqual([]);
  });

  it("reports missing AGENTS.md, Makefile target, check lane, and check-plan entry", () => {
    const violations = checkAppBoundaryRegistration({
      deployableApps: ["web", "orphan-app"],
      agentsFiles: ["apps/web/AGENTS.md"],
      makefileText,
      checkPlanText,
    });
    expect(violations).toHaveLength(4);
    expect(violations.every((item) => item.includes("apps/orphan-app"))).toBe(
      true,
    );
  });
});

describe("checkSkillCatalogAndFrontmatter", () => {
  const catalogYaml = [
    "schema_version: 1",
    "skills:",
    "  - skill_id: example",
    "    manifests:",
    "      - version: 1.0.0",
    "        package_path: builtin/example/1.0.0",
  ].join("\n");

  it("passes when catalog, disk versions, and frontmatter align", () => {
    expect(
      checkSkillCatalogAndFrontmatter({
        catalogYaml,
        builtinSkillDirs: ["builtin/example/1.0.0"],
        builtinSkillDocs: new Map([
          [
            "builtin/example/1.0.0",
            "---\nname: example\ndescription: ok\n---\n# Example\n",
          ],
        ]),
        agentSkillDocs: new Map([
          ["demo-skill", "---\nname: demo-skill\ndescription: demo\n---\n"],
        ]),
      }),
    ).toEqual([]);
  });

  it("detects unlisted skill dirs, mismatched frontmatter names, and missing descriptions", () => {
    const violations = checkSkillCatalogAndFrontmatter({
      catalogYaml,
      builtinSkillDirs: ["builtin/example/1.0.0", "builtin/stray/1.0.0"],
      builtinSkillDocs: new Map([
        ["builtin/example/1.0.0", "---\nname: wrong-name\n---\n"],
      ]),
      agentSkillDocs: new Map([["demo-skill", "---\nname: other-name\n---\n"]]),
    });
    expect(violations).toHaveLength(4);
    expect(violations[0]).toContain("wrong-name");
    expect(violations[1]).toContain("builtin/stray/1.0.0");
    expect(violations[2]).toContain("other-name");
    expect(violations[3]).toContain("description");
  });
});

describe("checkAgentsDocBudget", () => {
  it("allows files within budget and rejects files exceeding line or byte limits", () => {
    expect(
      checkAgentsDocBudget({
        documents: [{ file: "AGENTS.md", content: "# ok\nline 2\n" }],
        defaultBudget: { maxLines: 10, maxBytes: 100 },
        overrides: { "AGENTS.md": { maxLines: 5, maxBytes: 50 } },
      }),
    ).toEqual([]);

    const violations = checkAgentsDocBudget({
      documents: [
        {
          file: "apps/demo/AGENTS.md",
          content: "a".repeat(120) + "\n2\n3\n4\n",
        },
      ],
      defaultBudget: { maxLines: 3, maxBytes: 100 },
      overrides: {},
    });
    expect(violations).toHaveLength(2);
    expect(violations[0]).toContain("exceeds budget of 3 lines");
    expect(violations[1]).toContain("exceeds budget of 100 bytes");
  });
});

describe("checkPublicDocsHygiene", () => {
  it("allows English docs, placeholder home paths, CIDR masks, and documented self-hosting example IP", () => {
    expect(
      checkPublicDocsHygiene({
        documents: [
          {
            file: "docs/self-hosting.md",
            content:
              "Replace 192.168.1.10 and /Users/alice/work or /home/user/repo and 10.0.0.0/8.\n",
          },
        ],
      }),
    ).toEqual([]);
  });

  it("rejects CJK ideographs, personal home paths, and non-example private IPs", () => {
    const violations = checkPublicDocsHygiene({
      documents: [
        {
          file: "docs/notes.md",
          content: [
            "Greeting: \u4f60\u597d",
            "Path: /Users/jdoe/private/linger",
            "Host: http://192.168.20.42:8080",
          ].join("\n"),
        },
      ],
    });
    expect(violations).toHaveLength(3);
    expect(violations[0]).toContain("CJK ideographs");
    expect(violations[1]).toContain("/Users/jdoe/");
    expect(violations[2]).toContain("192.168.20.42");
  });
});

describe("live repository", () => {
  it("passes all static repository rules", () => {
    const { violations } = runRepoRuleChecks();
    expect(violations).toEqual([]);
  });
});
