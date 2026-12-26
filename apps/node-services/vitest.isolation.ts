import { globSync, readFileSync } from "node:fs";
import { join } from "node:path";

// A module cache shared across files makes a later file's vi.mock ineffective
// once an earlier file imported the real module, so files that mock modules
// keep a fresh module graph. Detecting them from the source at config load
// means a new mocking file can never land in a shared project by omission.
const MODULE_MOCK_PATTERN = /\bvi\.(mock|doMock|resetModules)\(/;
// Worker threads share one process-wide ICU/glibc timezone, so files that stub
// TZ run in forked processes where process.env.TZ takes effect cleanly.
const PROCESS_TZ_STUB_PATTERN =
  /\b(?:vi\.stubEnv\(\s*["']TZ["']|process\.env\.TZ\b)/;

export function usesModuleMocks(source: string): boolean {
  return MODULE_MOCK_PATTERN.test(source);
}

export function usesProcessTimeZoneStub(source: string): boolean {
  return PROCESS_TZ_STUB_PATTERN.test(source);
}

export interface TestFilePartition {
  forks: string[];
  isolated: string[];
  shared: string[];
}

export interface PartitionTestFilesOptions {
  alwaysIsolated?: readonly string[];
  exclude?: readonly string[];
}

export function partitionTestFiles(
  root: string,
  pattern: string,
  options: PartitionTestFilesOptions = {},
): TestFilePartition {
  const excluded = new Set(options.exclude ?? []);
  const alwaysIsolated = new Set(options.alwaysIsolated ?? []);
  const forks: string[] = [];
  const isolated: string[] = [];
  const shared: string[] = [];
  for (const rawFile of globSync(pattern, { cwd: root }).sort()) {
    const file = rawFile.replaceAll("\\", "/");
    if (excluded.has(file)) continue;
    const source = readFileSync(join(root, file), "utf8");
    if (usesProcessTimeZoneStub(source)) {
      forks.push(file);
    } else if (alwaysIsolated.has(file) || usesModuleMocks(source)) {
      isolated.push(file);
    } else {
      shared.push(file);
    }
  }
  return { forks, isolated, shared };
}
