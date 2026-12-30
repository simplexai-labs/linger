import type { components } from "@linger/wire-contracts/teamhub-public/types";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useRef, useState } from "react";
import { useParams } from "react-router";

import { Button } from "@/components/ui/button";
import { FormFeedback } from "@/components/ui/form-feedback";
import { Skeleton } from "@/components/ui/skeleton";
import { tenantExternalConnectionsQueryOptions } from "@/features/apps/connected-apps-queries";
import { tenantRoomsQueryOptions } from "@/features/rooms/room-queries";
import { requireRoomRouteParam } from "@/features/rooms/room-route-params";
import {
  SettingsCard,
  SettingsPage,
  SettingsSection,
  SettingRow,
} from "@/features/settings/settings-ui";
import { idempotencyHeader, teamHubData } from "@/features/teamhub/teamhub-api";
import { createTeamHubIdempotencyKey } from "@/features/teamhub/teamhub-client";
import { TeamHubError } from "@/features/teamhub/teamhub-error";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import { formatLocale } from "@/i18n/language";
import { useT, useTranslation } from "@/i18n/use-translation";
import { migrationMessages as m } from "./migration.messages";

type Plan = components["schemas"]["ConfigurationPlan"];
type Draft = components["schemas"]["ConfigurationDraft"];

function Failure({ error }: { error: unknown }) {
  const t = useT();
  if (!error) return null;
  const code = error instanceof TeamHubError ? error.code : "";
  const message =
    code === "FORBIDDEN"
      ? m.owner
      : code === "CONFIGURATION_SENSITIVE"
        ? m.sensitive
        : code === "CONFIGURATION_CONFLICT"
          ? m.changed
          : m.error;
  const field =
    error instanceof TeamHubError && code === "CONFIGURATION_SENSITIVE"
      ? error.details?.[0]?.field
      : undefined;
  return (
    <FormFeedback tone="danger">
      {t(message)}
      {field ? <code className="block wrap-anywhere">{field}</code> : null}
    </FormFeedback>
  );
}

function download(bundle: string) {
  const bytes = Uint8Array.from(atob(bundle), (c) => c.charCodeAt(0));
  const link = document.createElement("a");
  link.href = URL.createObjectURL(
    new Blob([bytes], { type: "application/zip" }),
  );
  link.download = "linger-configuration.zip";
  link.click();
  setTimeout(() => URL.revokeObjectURL(link.href), 1000);
}

export function MigrationPage() {
  const tenantId = requireRoomRouteParam(useParams().tenantId, "Tenant");
  const { client } = useTeamHubRuntime();
  const { language, t } = useTranslation();
  const cache = useQueryClient();
  const params = { path: { tenantId } };
  const queryKey = ["teamhub", tenantId, "configuration"];
  const mirror = useQuery({
    queryKey,
    queryFn: ({ signal }) =>
      teamHubData(
        client.api.GET("/v0/tenants/{tenantId}/configuration/mirror", {
          params,
          signal,
        }),
      ),
    retry: false,
    gcTime: 0,
  });
  const write = useMutation({
    gcTime: 0,
    mutationFn: async (exportZip: boolean) => {
      if (exportZip) {
        const result = await teamHubData(
          client.api.POST("/v0/tenants/{tenantId}/configuration/exports", {
            params,
          }),
        );
        download(result.bundle);
        return result.mirror;
      }
      return teamHubData(
        client.api.POST("/v0/tenants/{tenantId}/configuration/mirror/refresh", {
          params,
        }),
      );
    },
    onSuccess: (value) => cache.setQueryData(queryKey, value),
  });
  const data = mirror.data;
  if (!data)
    return (
      <SettingsPage title={t(m.title)}>
        {mirror.isPending ? (
          <Skeleton className="h-40" />
        ) : (
          <Failure error={mirror.error} />
        )}
      </SettingsPage>
    );
  return (
    <SettingsPage
      title={t(m.title)}
      actions={
        <Button
          tone="primary"
          data-voice-risk="never"
          loading={write.isPending && write.variables}
          disabled={write.isPending}
          onClick={() => write.mutate(true)}
        >
          {t(m.export)}
        </Button>
      }
    >
      <SettingsCard>
        <SettingRow label={t(m.included)} description={t(m.scope)} />
        <SettingRow label={t(m.excluded)} description={t(m.exclusions)} />
      </SettingsCard>
      <SettingsSection title={t(m.mirror)}>
        <SettingsCard>
          <SettingRow label={t(m.oneWay)} description={t(m.note)}>
            <Button
              loading={write.isPending && !write.variables}
              disabled={write.isPending}
              onClick={() => write.mutate(false)}
            >
              {t(m.refresh)}
            </Button>
          </SettingRow>
          <SettingRow
            label={
              data.last_sync_at
                ? t(m.last, {
                    time: new Date(data.last_sync_at).toLocaleString(
                      formatLocale(language),
                    ),
                  })
                : t(m.empty)
            }
            description={t(m.counts, {
              agents: data.agent_count,
              rules: data.automation_count,
              version: data.format_version,
            })}
            footer={
              data.folder ? (
                <details className="mt-1 text-xs text-muted-foreground">
                  <summary className="cursor-pointer">{t(m.location)}</summary>
                  <code className="break-all">{data.folder}</code>
                </details>
              ) : null
            }
          />
        </SettingsCard>
        <Failure error={write.error} />
      </SettingsSection>
      <ImportSection key={tenantId} tenantId={tenantId} />
      {data.locked_rules.length > 0 ? (
        <SettingsSection title={t(m.locked)} description={t(m.rebind)}>
          {data.locked_rules.map((rule) => (
            <LockedRule
              key={rule.portable_id}
              rule={rule}
              tenantId={tenantId}
            />
          ))}
        </SettingsSection>
      ) : null}
    </SettingsPage>
  );
}

async function readBundle(file: File) {
  if (file.size > 8 * 1024 * 1024) throw new RangeError();
  const bytes = new Uint8Array(await file.arrayBuffer());
  const chunks = [];
  for (let i = 0; i < bytes.length; i += 32768)
    chunks.push(String.fromCharCode(...bytes.subarray(i, i + 32768)));
  return btoa(chunks.join(""));
}

function ImportSection({ tenantId }: { tenantId: string }) {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const cache = useQueryClient();
  const file = useRef<HTMLInputElement>(null);
  const path = { tenantId };
  const preview = useMutation({
    gcTime: 0,
    mutationFn: async (zip: File) => {
      const bundle = await readBundle(zip);
      const plan = await teamHubData(
        client.api.POST(
          "/v0/tenants/{tenantId}/configuration/imports/preview",
          { params: { path }, body: { bundle } },
        ),
      );
      return { bundle, plan, key: createTeamHubIdempotencyKey() };
    },
  });
  const apply = useMutation({
    gcTime: 0,
    mutationFn: async (review: { bundle: string; plan: Plan; key: string }) =>
      teamHubData(
        client.api.POST("/v0/tenants/{tenantId}/configuration/imports/apply", {
          params: { path, header: idempotencyHeader(review.key) },
          body: {
            bundle: review.bundle,
            preview_digest: review.plan.preview_digest,
          },
        }),
      ),
    onSuccess: async () => {
      preview.reset();
      await cache.invalidateQueries({ queryKey: ["teamhub"] });
    },
  });
  const review = preview.data;
  const plan = apply.data ?? review?.plan;
  return (
    <SettingsSection title={t(m.import)}>
      <SettingsCard>
        <SettingRow label={t(m.zip)} description={t(m.importNote)}>
          <input
            ref={file}
            hidden
            type="file"
            accept=".zip,application/zip"
            onChange={(event) => {
              const zip = event.target.files?.[0];
              if (zip) {
                apply.reset();
                preview.mutate(zip);
              }
              event.target.value = "";
            }}
          />
          <Button
            loading={preview.isPending}
            disabled={apply.isPending}
            onClick={() => file.current?.click()}
          >
            {t(m.preview)}
          </Button>
        </SettingRow>
        {plan ? (
          <div className="space-y-3 px-4 py-3">
            <h3 className="text-sm font-medium">
              {t(apply.data ? m.done : m.review)}
            </h3>
            <Summary plan={plan} />
            <div className="flex flex-wrap gap-2">
              {review && !apply.data ? (
                <Button
                  tone="primary"
                  data-voice-risk="never"
                  loading={apply.isPending}
                  onClick={() => apply.mutate(review)}
                >
                  {t(m.confirm)}
                </Button>
              ) : null}
              <Button
                data-voice-close
                disabled={apply.isPending}
                onClick={() => {
                  preview.reset();
                  apply.reset();
                }}
              >
                {t(m.cancel)}
              </Button>
            </div>
          </div>
        ) : null}
      </SettingsCard>
      <Failure error={preview.error ?? apply.error} />
    </SettingsSection>
  );
}

function Summary({ plan }: { plan: Plan }) {
  const t = useT();
  const terms: Record<string, string> = {
    generation_language: t(m.language),
    web_search: t(m.search),
    voice: t(m.voice),
    login: t(m.login),
  };
  const labels = (values: string[]) =>
    values.map((value) => terms[value] ?? value);
  return (
    <div className="space-y-2 text-xs text-muted-foreground" role="status">
      <p>
        {t(m.summary, {
          agents: plan.new_agents,
          rules: plan.locked_automations,
          same: plan.unchanged,
        })}
      </p>
      {plan.pending_agents > 0 ? (
        <p>{t(m.pending, { countPending: plan.pending_agents })}</p>
      ) : null}
      <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1">
        {(
          [
            [m.conflicts, plan.conflicts],
            [m.overwrite, labels(plan.overwrite_settings)],
            [m.auth, labels(plan.reauthorize_required)],
            [m.models, plan.redownload_required],
          ] as const
        ).map(([label, items]) => (
          <div key={t(label)} className="contents">
            <dt>{t(label)}</dt>
            <dd className="wrap-anywhere text-foreground">
              {items.join(", ") || t(m.none)}
            </dd>
          </div>
        ))}
      </dl>
    </div>
  );
}

function selection(form: FormData, key: string) {
  const value = form.get(key);
  return typeof value === "string" ? value : "";
}

function LockedRule({ rule, tenantId }: { rule: Draft; tenantId: string }) {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const cache = useQueryClient();
  const rooms = useQuery(tenantRoomsQueryOptions(client, tenantId));
  const apps = useQuery({
    ...tenantExternalConnectionsQueryOptions(client, tenantId),
    enabled: !!rule.listener_provider,
  });
  const [confirmDismiss, setConfirmDismiss] = useState(false);
  const action = useMutation({
    mutationFn: (form: FormData | "dismiss") =>
      form === "dismiss"
        ? teamHubData(
            client.api.POST(
              "/v0/tenants/{tenantId}/configuration/automations/dismiss",
              {
                params: { path: { tenantId } },
                body: { portable_id: rule.portable_id },
              },
            ),
          )
        : teamHubData(
            client.api.POST(
              "/v0/tenants/{tenantId}/configuration/automations/enable",
              {
                params: { path: { tenantId } },
                body: {
                  portable_id: rule.portable_id,
                  room_id: selection(form, "room"),
                  connection_id: rule.listener_provider
                    ? selection(form, "connection")
                    : undefined,
                  confirm_enable: true,
                },
              },
            ),
          ),
    onSuccess: (value) =>
      cache.setQueryData(["teamhub", tenantId, "configuration"], value),
  });
  return (
    <SettingsCard className="p-4 text-sm wrap-anywhere" divided={false}>
      <details>
        <summary className="cursor-pointer">{rule.name}</summary>
        <p className="mt-2 whitespace-pre-wrap">{rule.instruction}</p>
        <p className="mt-2 text-xs text-muted-foreground">
          {rule.schedule || rule.listener_provider}
        </p>
        {rule.agent_target ? (
          <p className="text-xs">{t(m.target, { agent: rule.agent_target })}</p>
        ) : null}
        {confirmDismiss ? (
          <div className="mt-3 space-y-2">
            <p className="text-xs text-muted-foreground">
              {t(rule.listener_provider ? m.dismissListener : m.dismissNote)}
            </p>
            <div className="flex flex-wrap gap-2">
              <Button
                tone="danger"
                data-voice-risk="never"
                loading={action.isPending}
                onClick={() => action.mutate("dismiss")}
              >
                {t(m.confirmDismiss)}
              </Button>
              <Button
                data-voice-close
                disabled={action.isPending}
                onClick={() => setConfirmDismiss(false)}
              >
                {t(m.keep)}
              </Button>
            </div>
          </div>
        ) : (
          <form
            className="mt-3 flex flex-wrap gap-2"
            onSubmit={(e) => {
              e.preventDefault();
              action.mutate(new FormData(e.currentTarget));
            }}
          >
            <select
              name="room"
              aria-label={t(m.room)}
              className="max-w-full rounded-lg border px-2 text-xs"
              required
              defaultValue=""
            >
              <option disabled value="">
                {t(m.room)}
              </option>
              {rooms.data?.items.map((room) => (
                <option key={room.id} value={room.id}>
                  {room.name}
                </option>
              ))}
            </select>
            {rule.listener_provider ? (
              <select
                name="connection"
                aria-label={t(m.connection)}
                className="max-w-full rounded-lg border px-2 text-xs"
                required
                defaultValue=""
              >
                <option disabled value="">
                  {t(m.connection)}
                </option>
                {apps.data?.connections
                  .filter(
                    (c) =>
                      c.provider === rule.listener_provider &&
                      c.status === "active" &&
                      c.auto_reminders,
                  )
                  .map((c) => (
                    <option key={c.id} value={c.id}>
                      {c.identity_label ?? c.provider}
                    </option>
                  ))}
              </select>
            ) : null}
            <Button
              data-voice-risk="never"
              type="submit"
              loading={action.isPending}
            >
              {t(m.enable)}
            </Button>
            <Button
              type="button"
              tone="danger"
              data-voice-risk="never"
              disabled={action.isPending}
              onClick={() => {
                action.reset();
                setConfirmDismiss(true);
              }}
            >
              {t(m.dismiss)}
            </Button>
          </form>
        )}
        <Failure error={action.error ?? rooms.error ?? apps.error} />
      </details>
    </SettingsCard>
  );
}
