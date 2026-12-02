export const DEFAULT_RELEASE_REPO: string;
export const DEFAULT_GITHUB_API_BASE_URL: string;
export const DEFAULT_REQUEST_TIMEOUT_MS: number;
export const DESKTOP_TAG_PREFIX: string;
export const SHELL_TAG_PREFIX: string;
export const CHECKSUMS_FILE: string;
export const MANIFEST_FILE: string;
export const SIGNATURE_FILE: string;
export const DEFAULT_UPDATE_MANIFEST_PATH: string;

export class ReleaseVerificationError extends Error {
  readonly code: string;
  constructor(code: string, message: string);
}

export interface ParsedDesktopTag {
  readonly tag: string;
  readonly version: string;
  readonly isPrerelease: boolean;
}

export interface VerifiedAssetStat {
  readonly sha256: string;
  readonly size: number;
}

export interface VerifyReleaseResult {
  readonly ok: true;
  readonly mode: "local" | "published";
  readonly repo?: string;
  readonly tag: string;
  readonly version: string;
  readonly prerelease: boolean;
  readonly draft: boolean;
  readonly latestChecked: boolean;
  readonly manifestVerified: boolean;
  readonly digestMode?: "download" | "api";
  readonly assetCount: number;
  readonly assets: string[];
}

export function parseDesktopTag(tag: string): ParsedDesktopTag;
export function expectedUpdatePackages(version: string): Record<string, string>;
export function expectedReleaseAssets(
  version: string,
  options?: { includeManifest?: boolean },
): string[];
export function loadUpdatePublicKey(updateManifestPath?: string): string;
export function parseSha256Sums(content: string): Map<string, string>;
export function verifyUpdateManifest(
  manifestBytes: Buffer,
  signatureText: string,
  options: {
    expectedVersion: string;
    publicKeyPem: string;
    assets: ReadonlyMap<string, VerifiedAssetStat>;
  },
): {
  schema: 2;
  version: string;
  packages: Record<string, { file: string; sha256: string; size: number }>;
};
export function verifyLocalReleaseDirectory(options: {
  dir: string;
  tag: string;
  allowMissingManifest?: boolean;
  updateManifestPath?: string;
}): Promise<VerifyReleaseResult>;
export function verifyPublishedRelease(options: {
  repo?: string;
  tag: string;
  token?: string;
  allowDraft?: boolean;
  allowMissingManifest?: boolean;
  digestMode?: "download" | "api";
  apiBaseUrl?: string;
  updateManifestPath?: string;
  fetchImpl?: typeof fetch;
  requestTimeoutMs?: number;
}): Promise<VerifyReleaseResult>;
export function parseCliArguments(argv: string[]): {
  repo: string;
  tag: string;
  dir: string | undefined;
  allowDraft: boolean;
  allowMissingManifest: boolean;
  digestMode: string;
  apiBaseUrl: string;
  updateManifestPath: string;
  json: boolean;
};
