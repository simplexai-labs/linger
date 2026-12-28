export declare const SKYDIVE_NATIVE_TARGETS: Set<string>;

export interface FetchSkydivePrebuiltOptions {
  target?: string;
  destDir?: string;
  localDir?: string;
  localArchive?: string;
  allowUnpinnedLocal?: boolean;
  force?: boolean;
}

export interface FetchSkydivePrebuiltResult {
  source: "local-dir" | "local-archive" | "cached" | "skipped" | "remote";
  destDir: string;
  target: string;
  sha256?: string;
  skipped?: boolean;
}

export declare function fetchSkydivePrebuilt(
  options?: FetchSkydivePrebuiltOptions,
): Promise<FetchSkydivePrebuiltResult>;
