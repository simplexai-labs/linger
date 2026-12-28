export type LocalModelsPickerErrorCode =
  | "CANCELLED"
  | "NOT_AVAILABLE"
  | "INVALID_PATH"
  | "FAILED";

export interface LocalModelsPickerSuccess {
  readonly ok: true;
  readonly path: string;
}

export interface LocalModelsPickerFailure {
  readonly ok: false;
  readonly code: LocalModelsPickerErrorCode;
  readonly message?: string;
}

export type LocalModelsPickerResult =
  | LocalModelsPickerSuccess
  | LocalModelsPickerFailure;

export interface DesktopLocalModelsPicker {
  readonly pickDirectory?: () => Promise<LocalModelsPickerResult>;
  readonly pickModelFile?: () => Promise<LocalModelsPickerResult>;
}

interface AmbientLingerDesktopStorage {
  localModelsStorage?: {
    pickDirectory?: () => Promise<LocalModelsPickerResult>;
    pickModelFile?: () => Promise<LocalModelsPickerResult>;
  };
}

/**
 * Reads optional native folder and GGUF file pickers exposed by the Linger
 * Desktop shell without importing across the `apps/desktop` boundary.
 */
export function getDesktopLocalModelsPicker(): DesktopLocalModelsPicker | null {
  if (typeof window === "undefined") return null;
  const desktop = (window as { lingerDesktop?: AmbientLingerDesktopStorage })
    .lingerDesktop;
  const storage = desktop?.localModelsStorage;
  if (!storage) return null;
  const pickDirectory =
    typeof storage.pickDirectory === "function"
      ? () => storage.pickDirectory!()
      : undefined;
  const pickModelFile =
    typeof storage.pickModelFile === "function"
      ? () => storage.pickModelFile!()
      : undefined;
  if (!pickDirectory && !pickModelFile) return null;
  return {
    ...(pickDirectory ? { pickDirectory } : {}),
    ...(pickModelFile ? { pickModelFile } : {}),
  };
}
