import { Select, SelectItem } from "@/components/ui/select";
import {
  SettingRow,
  SettingsStatusBadge,
} from "@/features/settings/settings-ui";
import { useT } from "@/i18n/use-translation";

import {
  canonicalizeShortcutForPlatform,
  formatShortcutForDisplay,
  type SkydivePlatform,
} from "./skydive-bridge";
import { skydiveSettingsMessages as m } from "./skydive-settings.messages";

const MAC_SHORTCUT_PRESETS = [
  "Command+Shift+Space",
  "Option+Space",
  "Control+Space",
  "Command+Space",
  "Control+Option+Space",
] as const;

const NON_MAC_SHORTCUT_PRESETS = [
  "Ctrl+Shift+Space",
  "Alt+Space",
  "Ctrl+Space",
  "Ctrl+Alt+Space",
  "Alt+Shift+Space",
] as const;

export function SkydiveShortcutRow({
  busy,
  capabilities,
  companionConnected,
  onSaveShortcut,
  platform,
  running,
  shortcut,
}: {
  busy: boolean;
  capabilities?: readonly string[];
  companionConnected: boolean;
  onSaveShortcut: (nextShortcut: string) => void;
  platform: SkydivePlatform;
  running: boolean;
  shortcut: string;
}) {
  const t = useT();
  const presets: readonly string[] =
    platform === "darwin" ? MAC_SHORTCUT_PRESETS : NON_MAC_SHORTCUT_PRESETS;
  const currentValue = canonicalizeShortcutForPlatform(shortcut, platform);
  const disabled = currentValue === "none";
  const showWinHotkeyConflict =
    !disabled &&
    platform === "win32" &&
    running &&
    companionConnected &&
    Array.isArray(capabilities) &&
    !capabilities.includes("hotkey");

  const options =
    disabled || presets.includes(currentValue)
      ? presets
      : [currentValue, ...presets];

  return (
    <SettingRow
      footer={
        showWinHotkeyConflict ? (
          <div className="mt-2 flex flex-wrap items-center gap-2 text-xs">
            <SettingsStatusBadge tone="warning">
              {t(m.shortcutConflictBadge)}
            </SettingsStatusBadge>
          </div>
        ) : undefined
      }
      label={t(m.launcherShortcutLabel)}
    >
      <div className="min-w-0">
        <Select
          align="right"
          aria-label={t(m.launcherShortcutLabel)}
          disabled={busy}
          onValueChange={(value) => {
            if (value === currentValue) return;
            onSaveShortcut(value);
          }}
          value={currentValue}
          variant="pill"
        >
          {options.map((option) => (
            <SelectItem key={option} value={option}>
              {formatShortcutForDisplay(option, platform)}
            </SelectItem>
          ))}
          <SelectItem value="none">{t(m.disableShortcut)}</SelectItem>
        </Select>
      </div>
    </SettingRow>
  );
}
