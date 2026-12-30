// The release contract and the Desktop bridge share the same package identity.
// The Computer daemon repeats this value as officialMarketplace.
export const defaultMarketplace = "simplexai-labs/linger-plugins";

export function githubRepository(input: string): string | undefined {
  const match =
    /^(?:https:\/\/github\.com\/)?([a-z0-9](?:[a-z0-9-]{0,37}[a-z0-9])?)\/([a-z0-9_.-]{1,104})\/?$/i.exec(
      input.trim(),
    );
  if (!match) return;
  const repo = match[2]!.replace(/\.git$/i, "");
  if (!repo || repo.length > 100 || /^\.{1,2}$|\.git$/i.test(repo)) return;
  return (match[1] + "/" + repo).toLowerCase();
}

export interface PackageIdentity {
  id: string;
  version: string;
  sha256: string;
}

export interface CatalogPlugin extends PackageIdentity {
  name: string;
  description: string;
  capabilities: ("runtime" | "connector" | "skill" | "channel")[];
  platforms: string[];
  requirements: string[];
  npm_packages: string[];
  connector_urls: string[];
  runs_local_code: boolean;
  manifest_version: number;
  asset: string;
  size: number;
  icon_sha256?: string;
}

export interface Marketplace {
  repo: string;
  catalog?: {
    name: string;
    release: string;
    plugins: CatalogPlugin[];
    withdrawn: { id: string; versions: string[]; reason: string }[];
  };
  /** SVG text by the `icon_sha256` that verified it. */
  icons?: Record<string, string>;
  failed?: boolean;
}

export type PackageReview = Pick<
  CatalogPlugin,
  | "capabilities"
  | "requirements"
  | "npm_packages"
  | "connector_urls"
  | "runs_local_code"
>;

export interface PackageReceipt extends PackageIdentity {
  repo: string;
  review?: PackageReview;
}

export interface MarketplaceState {
  sources: Marketplace[];
  installed: PackageReceipt[];
  platform: string;
}

export type MarketplaceRequest =
  | { action: "list" }
  | { action: "add" | "remove"; repo: string }
  /** Without a repository, every source. */
  | { action: "refresh"; repo?: string }
  | ({
      action: "install";
      repo: string;
      release: string;
      previous?: string;
    } & PackageIdentity);

export type MarketplaceResult =
  | { ok: true; published: PackageReceipt }
  | { ok: true; state: MarketplaceState }
  | {
      ok: false;
      error:
        | "invalid"
        | "duplicate"
        | "unavailable"
        | "changed"
        | "conflict"
        | "modified"
        | "corrupt"
        | "failed";
      message?: string;
    };

/** Whether this release can install the listing on a Computer's platform. */
export function supportsPlugin(
  { manifest_version, platforms }: CatalogPlugin,
  platform: string,
): boolean {
  return (
    manifest_version === 1 &&
    (!platforms.length || platforms.includes(platform))
  );
}

// The publisher accepts three canonical decimal components, without prereleases.
export function newerVersion(candidate: string, installed: string): boolean {
  return candidate.localeCompare(installed, "en", { numeric: true }) > 0;
}
