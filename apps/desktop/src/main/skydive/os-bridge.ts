import { globalShortcut, shell } from "electron";

import type {
  SkydivePermissionAction,
  SkydivePermissionName,
  SkydivePermissionsStatus,
} from "../../shared/api.js";
import { SYSTEM_SETTINGS_URL } from "../system-permissions.js";

export function defaultPermissionsForPlatform(
  platform: "darwin" | "win32" | "linux",
): SkydivePermissionsStatus {
  if (platform === "win32") {
    return {
      screen_recording: "granted",
      accessibility: "granted",
      microphone: "not_determined",
      relaunch_required: false,
    };
  }
  return {
    screen_recording: "not_determined",
    accessibility: "denied",
    microphone: "not_determined",
    relaunch_required: false,
  };
}

export function macPermissionSettingsUrl(
  permission: SkydivePermissionName,
  action?: SkydivePermissionAction,
): string {
  if (action === "open_sound_settings") {
    return "x-apple.systempreferences:com.apple.Sound-Settings.extension";
  }
  return SYSTEM_SETTINGS_URL[permission];
}

export function winPermissionSettingsUrl(
  permission: SkydivePermissionName,
  action: SkydivePermissionAction,
): "ms-settings:sound" | "ms-settings:privacy-microphone" | undefined {
  if (action === "open_sound_settings") {
    return "ms-settings:sound";
  }
  if (permission === "microphone") {
    return "ms-settings:privacy-microphone";
  }
  return undefined;
}

export async function dispatchSkydivePermissionRequest(options: {
  readonly platform: "darwin" | "win32" | "linux";
  readonly permission: SkydivePermissionName;
  readonly action: SkydivePermissionAction;
  readonly running: boolean;
  readonly openExternal?: (url: string) => Promise<void>;
  readonly queryChildPermissions: () => Promise<void>;
  readonly requestChildPermission: (
    permission: SkydivePermissionName,
    action: SkydivePermissionAction,
  ) => Promise<SkydivePermissionsStatus>;
  readonly onRpcFailed: (error: string) => void;
}): Promise<{
  readonly updated?: SkydivePermissionsStatus;
  readonly emitStatus: boolean;
}> {
  const { platform, permission, action, running } = options;
  const opener =
    options.openExternal ?? ((url: string) => shell.openExternal(url));

  if (platform === "win32") {
    const winUrl = winPermissionSettingsUrl(permission, action);
    if (
      winUrl &&
      (action === "open_settings" ||
        action === "open_sound_settings" ||
        permission === "microphone")
    ) {
      await opener(winUrl).catch(() => {});
    }
    await options.queryChildPermissions();
    return { emitStatus: true };
  }

  if (action === "open_sound_settings") {
    if (platform === "darwin") {
      await opener(macPermissionSettingsUrl(permission, action)).catch(
        () => {},
      );
    }
    await options.queryChildPermissions();
    return { emitStatus: true };
  }

  if (running) {
    try {
      const updated = await options.requestChildPermission(permission, action);
      return { updated, emitStatus: true };
    } catch (error) {
      options.onRpcFailed(String(error));
    }
  }
  if (platform === "darwin") {
    await opener(macPermissionSettingsUrl(permission, action)).catch(() => {});
  }
  return { emitStatus: false };
}

export class GlobalShortcutBridge {
  #registeredShortcut: string | undefined;

  constructor(
    private readonly options: {
      readonly platform: "darwin" | "win32" | "linux";
      readonly registerShortcut?: (
        accelerator: string,
        cb: () => void,
      ) => boolean;
      readonly unregisterShortcut?: (accelerator: string) => void;
    },
  ) {}

  register(
    accelerator: string,
    onTrigger: () => void,
    onRegisterFailed?: (error: string) => void,
  ): void {
    // Both macOS (LingerSkydive.app Carbon HotKeyManager) and Windows
    // (skydive-helper.exe RegisterHotKey) register and hot-update
    // launcherShortcut natively; skip Electron globalShortcut on both to
    // prevent self-conflicts.
    if (
      this.options.platform === "darwin" ||
      this.options.platform === "win32"
    ) {
      return;
    }
    if (!accelerator || accelerator === "none") return;
    try {
      const registerFn =
        this.options.registerShortcut ??
        ((acc: string, cb: () => void) => globalShortcut.register(acc, cb));
      if (registerFn(accelerator, onTrigger)) {
        this.#registeredShortcut = accelerator;
      }
    } catch (error) {
      onRegisterFailed?.(String(error));
    }
  }

  unregister(): void {
    const acc = this.#registeredShortcut;
    this.#registeredShortcut = undefined;
    if (!acc) return;
    try {
      const unregisterFn =
        this.options.unregisterShortcut ??
        ((key: string) => globalShortcut.unregister(key));
      unregisterFn(acc);
    } catch {
      // Ignore shortcut teardown errors.
    }
  }
}
