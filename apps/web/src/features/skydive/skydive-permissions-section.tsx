import { Button } from "@/components/ui/button";
import {
  SettingRow,
  SettingsCard,
  SettingsSection,
  SettingsStatusBadge,
} from "@/features/settings/settings-ui";
import { useT } from "@/i18n/use-translation";

import type {
  SkydivePermissionAction,
  SkydivePermissionName,
  SkydivePermissionsBridge,
  SkydivePlatform,
  SkydiveStatus,
} from "./skydive-bridge";
import { skydiveSettingsMessages as m } from "./skydive-settings.messages";

export function SkydivePermissionsSection({
  busy,
  onRequestPermission,
  permissionsBridge,
  platform,
  status,
}: {
  busy: boolean;
  onRequestPermission: (
    permission: SkydivePermissionName,
    action: SkydivePermissionAction,
  ) => void;
  permissionsBridge?: SkydivePermissionsBridge;
  platform: SkydivePlatform;
  status: SkydiveStatus;
}) {
  const t = useT();
  if (platform !== "darwin") return null;

  const missingPermissions = (
    [
      {
        id: "screen_recording",
        label: t(m.permScreenRecording),
        value: status.permissions.screen_recording,
      },
      {
        id: "accessibility",
        label: t(m.permAccessibility),
        value: status.permissions.accessibility,
      },
      {
        id: "microphone",
        label: t(m.permMicrophone),
        value: status.permissions.microphone,
      },
    ] as const
  ).filter((perm) => perm.value !== "granted");

  if (
    missingPermissions.length === 0 &&
    !status.permissions.relaunch_required
  ) {
    return null;
  }

  const showRelaunch =
    Boolean(permissionsBridge) &&
    (status.permissions.relaunch_required ||
      status.permissions.screen_recording !== "granted");

  return (
    <SettingsSection
      actions={
        showRelaunch && permissionsBridge ? (
          <Button
            disabled={busy}
            onClick={() => {
              void permissionsBridge.act({
                action: "relaunch",
                subject: "linger",
              });
            }}
            size="compact"
            tone="secondary"
          >
            {t(m.relaunchLinger)}
          </Button>
        ) : undefined
      }
      title={t(m.macPermissionsTitle)}
    >
      <SettingsCard>
        {missingPermissions.map((perm) => (
          <SettingRow key={perm.id} label={perm.label}>
            <SettingsStatusBadge
              tone={perm.value === "denied" ? "warning" : "neutral"}
            >
              {perm.value === "denied"
                ? t(m.permRequired)
                : t(m.permNotDetermined)}
            </SettingsStatusBadge>
            <Button
              disabled={busy}
              onClick={() => onRequestPermission(perm.id, "prompt")}
              size="compact"
              tone="secondary"
            >
              {t(m.requestPermission)}
            </Button>
            <Button
              disabled={busy}
              onClick={() => onRequestPermission(perm.id, "open_settings")}
              size="compact"
              tone="ghost"
            >
              {t(m.openSettings)}
            </Button>
          </SettingRow>
        ))}
      </SettingsCard>
    </SettingsSection>
  );
}
