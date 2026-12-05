export interface PeResourceEntry {
  type: string | number;
  id: string | number;
  lang: string | number;
  codepage: number;
  bin: ArrayBuffer;
}

export const RT_MANIFEST: number;
export const CREATEPROCESS_MANIFEST_RESOURCE_ID: number;

export function enableLongPathAwareManifest(manifestXml: string): string;
export function patchManifestEntries(entries: PeResourceEntry[]): number;
export function applyExecutableResources(
  exePath: string,
  icoPath: string,
  version: string,
): Promise<void>;
