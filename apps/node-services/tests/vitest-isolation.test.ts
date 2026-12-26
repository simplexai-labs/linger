import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";

import {
  partitionTestFiles,
  usesModuleMocks,
  usesProcessTimeZoneStub,
} from "../vitest.isolation.js";

describe("Vitest isolation partition", () => {
  it("keeps module-mocking files isolated and TZ-stubbing files in forks", () => {
    expect(usesModuleMocks('vi.mock("./x", () => ({}));')).toBe(true);
    expect(usesModuleMocks("vi.doMock('./x');")).toBe(true);
    expect(usesModuleMocks("vi.resetModules();")).toBe(true);
    expect(usesModuleMocks("vi.fn(); vi.spyOn(console, 'log');")).toBe(false);

    expect(
      usesProcessTimeZoneStub('vi.stubEnv("TZ", "America/New_York");'),
    ).toBe(true);
    expect(usesProcessTimeZoneStub("process.env.TZ = 'UTC';")).toBe(true);
    expect(usesProcessTimeZoneStub('vi.stubEnv("NODE_ENV", "test");')).toBe(
      false,
    );
  });

  it("splits node-services test files cleanly without overlaps", () => {
    const root = fileURLToPath(new URL("..", import.meta.url));
    const roles = partitionTestFiles(root, "tests/memory/**/*.test.ts");
    expect(roles.forks).toContain("tests/memory/date.test.ts");
    expect(roles.forks).toContain("tests/memory/config.test.ts");
    expect(roles.forks).toContain("tests/memory/meeting-browser.test.ts");
    expect(roles.isolated).toContain("tests/memory/memory-browser.test.ts");
    const all = [...roles.forks, ...roles.isolated, ...roles.shared];
    expect(all.length).toBe(new Set(all).size);
    expect(all.every((file) => !file.includes("\\"))).toBe(true);
  });
});
