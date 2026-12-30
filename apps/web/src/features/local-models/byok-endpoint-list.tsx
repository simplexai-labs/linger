import { useState } from "react";

import { Button } from "@/components/ui/button";
import {
  SettingRow,
  SettingsCard,
  SettingsSection,
  SettingsStatusBadge,
} from "@/features/settings/settings-ui";
import { commonMessages } from "@/i18n/common.messages";
import { useT } from "@/i18n/use-translation";

import { newByokEndpointId } from "./byok-endpoint";
import { localModelsMessages as m } from "./local-models.messages";
import type { ModelSourceSwitcher } from "./model-source-panel";
import {
  byokEndpointHost,
  type ByokEndpointStatus,
} from "./model-source-queries";
import { RemoveConnectionDialog } from "./remove-connection-dialog";

/**
 * The BYOK endpoints a Computer keeps. Each one's models are offered to Agents
 * on their own; only "use for all" changes what the Computer's Agents run on.
 */
export function ByokEndpointList({
  disabled,
  endpoints,
  onEdit,
  switcher,
}: {
  disabled: boolean;
  endpoints: readonly ByokEndpointStatus[];
  /** Opens the form for a saved endpoint, or for a new one's fresh ID. */
  onEdit: (endpointId: string) => void;
  switcher: ModelSourceSwitcher;
}) {
  const t = useT();
  const [removing, setRemoving] = useState<ByokEndpointStatus | null>(null);
  const nameOf = ({ endpoint, other_model_ids = [] }: ByokEndpointStatus) => {
    if (!endpoint.model_id) return t(m.byokEndpointUnreadable);
    return other_model_ids.length
      ? t(m.byokModelAndMore, {
          count: other_model_ids.length,
          model: endpoint.model_id,
        })
      : endpoint.model_id;
  };

  return (
    <SettingsSection
      actions={
        <Button
          disabled={disabled}
          onClick={() => onEdit(newByokEndpointId())}
          size="compact"
          tone="subtle"
        >
          {t(m.byokAddEndpoint)}
        </Button>
      }
      description={t(m.byokEndpointsHint)}
      title={t(m.byokEndpoints)}
    >
      <SettingsCard>
        {endpoints.map((item) => {
          const host = byokEndpointHost(item);
          return (
            <SettingRow
              aria-label={[nameOf(item), host].filter(Boolean).join(" · ")}
              description={host ?? t(m.byokEndpointUnreadableHint)}
              key={item.id}
              label={nameOf(item)}
              role="group"
            >
              {item.active ? (
                <SettingsStatusBadge>{t(m.inUse)}</SettingsStatusBadge>
              ) : item.endpoint.configured ? (
                <Button
                  disabled={disabled}
                  loading={switcher.pending?.byok_endpoint_id === item.id}
                  onClick={() =>
                    switcher.request({
                      byok_endpoint_id: item.id,
                      mode: "byok",
                      runtime: "pi",
                    })
                  }
                  size="compact"
                  tone="subtle"
                >
                  {t(m.byokUseForAll)}
                </Button>
              ) : null}
              <Button
                disabled={disabled}
                onClick={() => onEdit(item.id)}
                size="compact"
                tone="ghost"
              >
                {t(commonMessages.edit)}
              </Button>
              <Button
                data-voice-risk="never"
                disabled={disabled}
                loading={switcher.pendingEndpointId === item.id}
                onClick={() => setRemoving(item)}
                size="compact"
                tone="ghost"
              >
                {t(commonMessages.remove)}
              </Button>
            </SettingRow>
          );
        })}
      </SettingsCard>
      {removing ? (
        <RemoveConnectionDialog
          description={t(m.byokRemoveHelp)}
          disabled={disabled}
          onClose={() => setRemoving(null)}
          onConfirm={() => {
            setRemoving(null);
            switcher.removeEndpoint(removing.id);
          }}
          title={t(m.removeTitle, { name: nameOf(removing) })}
        />
      ) : null}
    </SettingsSection>
  );
}
