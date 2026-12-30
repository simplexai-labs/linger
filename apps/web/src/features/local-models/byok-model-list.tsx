import { Cancel01Icon } from "@hugeicons/core-free-icons";

import { Button } from "@/components/ui/button";
import { Icon } from "@/components/ui/icon";
import { SettingsStatusBadge } from "@/features/settings/settings-ui";
import { useT } from "@/i18n/use-translation";

import { localModelsMessages as m } from "./local-models.messages";

/** The models one BYOK endpoint enables, default first. */
export function ByokModelList({
  disabled,
  modelIds,
  onRemove,
  onSetDefault,
}: {
  disabled: boolean;
  modelIds: readonly string[];
  onRemove: (modelId: string) => void;
  onSetDefault: (modelId: string) => void;
}) {
  const t = useT();
  return (
    <ul aria-label={t(m.byokEnabledModels)} className="mt-2 space-y-1">
      {modelIds.map((modelId, index) => (
        <li
          className="flex min-h-8 items-center gap-1 rounded-lg bg-muted/45 pr-1 pl-2.5"
          key={modelId}
        >
          <span
            className="min-w-0 flex-1 truncate font-mono text-xs"
            title={modelId}
          >
            {modelId}
          </span>
          {index === 0 ? (
            <SettingsStatusBadge>{t(m.byokDefaultModel)}</SettingsStatusBadge>
          ) : (
            <Button
              aria-label={t(m.byokSetDefaultModel, { model: modelId })}
              disabled={disabled}
              onClick={() => onSetDefault(modelId)}
              size="compact"
              tone="ghost"
            >
              {t(m.byokSetDefault)}
            </Button>
          )}
          <Button
            aria-label={t(m.byokRemoveModel, { model: modelId })}
            className="size-7!"
            data-voice-risk="never"
            disabled={disabled}
            onClick={() => onRemove(modelId)}
            size="compactIcon"
            title={t(m.byokRemoveModel, { model: modelId })}
            tone="ghost"
          >
            <Icon icon={Cancel01Icon} size={12} />
          </Button>
        </li>
      ))}
    </ul>
  );
}
