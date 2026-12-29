import { ArrowRight01Icon } from "@hugeicons/core-free-icons";
import { Link } from "react-router";

import { Icon } from "@/components/ui/icon";
import { SettingsCard, SettingsSection } from "@/features/settings/settings-ui";
import { useT } from "@/i18n/use-translation";

import type { SkydiveStatus } from "./skydive-bridge";
import { skydiveSettingsMessages as m } from "./skydive-settings.messages";
import { SkydiveSttRow } from "./skydive-stt-row";
import { SkydiveTtsRow } from "./skydive-tts-row";

export function SkydiveVoiceSection({
  busy,
  canInlineConfig,
  onConfigChanged,
  onSetSpeechEnabled,
  onSetSpokenReplies,
  status,
  tenantId,
  voiceHref,
}: {
  busy: boolean;
  canInlineConfig: boolean;
  onConfigChanged: () => void;
  onSetSpeechEnabled: (enabled: boolean) => Promise<boolean>;
  onSetSpokenReplies: (enabled: boolean) => Promise<boolean>;
  status: SkydiveStatus;
  tenantId: string;
  voiceHref: string;
}) {
  const t = useT();
  return (
    <SettingsSection
      actions={
        <Link
          className="inline-flex items-center gap-1 text-xs font-medium text-muted-foreground transition-colors hover:text-foreground"
          to={voiceHref}
        >
          <span>{t(m.openVoiceSettings)}</span>
          <Icon icon={ArrowRight01Icon} size={13} />
        </Link>
      }
      title={t(m.voiceSectionTitle)}
    >
      <SettingsCard>
        <SkydiveSttRow
          busy={busy}
          canInlineConfig={canInlineConfig}
          onConfigChanged={onConfigChanged}
          onSetSpeechEnabled={onSetSpeechEnabled}
          status={status}
          tenantId={tenantId}
          voiceHref={voiceHref}
        />
        <SkydiveTtsRow
          busy={busy}
          canInlineConfig={canInlineConfig}
          onConfigChanged={onConfigChanged}
          onSetSpokenReplies={onSetSpokenReplies}
          status={status}
          tenantId={tenantId}
          voiceHref={voiceHref}
        />
      </SettingsCard>
    </SettingsSection>
  );
}
