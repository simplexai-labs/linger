import type {
  SkydiveModelRequiredEvent,
  SkydivePermissionAction,
  SkydivePermissionName,
  SkydivePermissionsStatus,
} from "../../shared/api.js";
import type { HostIpcStatusFromChild } from "./ipc-client.js";

export interface SkydiveHostSupervisorOptions {
  readonly userData: string;
  readonly lingerHomeDir: string | (() => string);
  readonly localmodelsStateDir?: () => string | undefined;
  readonly localmodelsBaseDir?: () => string | undefined;
  readonly isPackaged: boolean;
  readonly resourcesPath?: string;
  readonly mainDir: string;
  readonly electronExecPath?: string;
  readonly hostAppPath?: string;
  readonly relaunchHost?: () => void;
  readonly bundleDirOverride?: string;
  readonly platform?: NodeJS.Platform;
  readonly arch?: string;
  readonly registerShortcut?: (accelerator: string, cb: () => void) => boolean;
  readonly unregisterShortcut?: (accelerator: string) => void;
  readonly openExternal?: (url: string) => Promise<void>;
  readonly restartBaseDelayMs?: number;
  readonly skipCompanionLaunch?: boolean;
  readonly onModelNotConfigured?: (
    event: SkydiveModelRequiredEvent,
  ) => void | Promise<void>;
}

export function extractPermissionBlockedUpdate(data: unknown): {
  readonly permissions?: SkydivePermissionsStatus;
  readonly promptPermission?: SkydivePermissionName;
  readonly promptAction?: SkydivePermissionAction;
} {
  const info = data as {
    missing?: SkydivePermissionName[];
    permissions?: SkydivePermissionsStatus;
  };
  const firstMissing = info.missing?.[0];
  const statusVal = firstMissing ? info.permissions?.[firstMissing] : undefined;
  return {
    ...(info.permissions ? { permissions: info.permissions } : {}),
    ...(firstMissing
      ? {
          promptPermission: firstMissing,
          promptAction: statusVal === "denied" ? "open_settings" : "prompt",
        }
      : {}),
  };
}

export function applyChildPermissionsUpdate(
  current: HostIpcStatusFromChild | undefined,
  permissions: SkydivePermissionsStatus | undefined,
): HostIpcStatusFromChild | undefined {
  if (!permissions || !current) return current;
  return { ...current, permissions };
}
