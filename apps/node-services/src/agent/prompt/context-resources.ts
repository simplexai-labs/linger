import { sha256Hex } from "@linger/service-kit/node";
import type { ExecutionContextRef } from "../executor/context-ref.js";
import {
  connectableAppsOnly,
  connectableAppsRule,
  connectedAppsAtRunStart,
  mailCanvasRule,
  webSearchProvidersLine,
} from "./connected-apps.js";
import type { InstructionTier } from "./instruction-tier.js";
import { renderConnectedAppContextSources } from "./personal-context-method.js";

/** Mutable per-Agent connected app and web search resources delivered via turn context. */
export interface ContextResourcesSnapshot {
  readonly connectedApps: boolean;
  readonly connectedAppKeys: readonly string[];
  readonly connectableAppKeys: readonly string[];
  readonly webSearchKeyBackends: readonly string[];
}

export interface RenderContextResourcesOptions {
  readonly contextKind: ExecutionContextRef["kind"];
  readonly tier: InstructionTier;
  readonly update: boolean;
}

export const REVOKED_CONTEXT_RESOURCES_BODY =
  "- Connected apps: no app currently has an account you can use.";

function renderMinimalMetaAppsLine(snapshot: ContextResourcesSnapshot): string {
  const hasFeishuMail = snapshot.connectableAppKeys.includes("feishu_mail");
  const connectable =
    snapshot.connectableAppKeys.length > 0
      ? snapshot.connectedApps
        ? ` Connectable apps: ${snapshot.connectableAppKeys.join(", ")}${hasFeishuMail ? " (use teamhub feishu-mail, never lark-cli mail directly)" : ""}.`
        : ` Connectable apps: ${snapshot.connectableAppKeys.join(", ")} (run teamhub apps connect <app-key> for an auth card instead of asking for credentials or using the browser; read public pages via teamhub web or browser${hasFeishuMail ? "; use teamhub feishu-mail, never lark-cli mail directly" : ""}).`
      : "";
  if (snapshot.connectedApps) {
    return `- Connected apps at Run start: ${snapshot.connectedAppKeys.length > 0 ? snapshot.connectedAppKeys.join(", ") : "none"}.${connectable}`;
  }
  if (snapshot.connectableAppKeys.length > 0) {
    return `- Connected apps: none.${connectable}`;
  }
  return "";
}

/**
 * Renders the canonical inner body for `<context-resources>` and
 * `<context-resources-update>`, excluding outer wrapper tags so the SHA-256
 * watermark stays identical across initial delivery and subsequent checks.
 */
export function renderContextResourcesBody(
  snapshot: ContextResourcesSnapshot,
  options: Pick<RenderContextResourcesOptions, "contextKind" | "tier">,
): string | null {
  if (options.contextKind === "document") return null;
  // AlterEgo Task Contexts deliver <connected-app-sources> and web search
  // providers append-only via <context-resources> / <context-resources-update>,
  // refreshing on activation and each prepareNextRun without recycling the
  // Runtime.
  if (options.contextKind === "alter_ego") {
    const parts = [
      renderConnectedAppContextSources(
        snapshot.connectedApps,
        snapshot.connectedAppKeys,
      ),
      webSearchProvidersLine(snapshot.webSearchKeyBackends),
    ].filter(Boolean);
    return parts.length > 0 ? parts.join("\n\n") : null;
  }
  const apps =
    options.tier === "minimal"
      ? renderMinimalMetaAppsLine(snapshot)
      : snapshot.connectedApps
        ? `- Connected apps: when this Run started, ${connectedAppsAtRunStart(snapshot.connectedAppKeys)}.${mailCanvasRule(snapshot.connectedAppKeys)}${connectableAppsRule(snapshot.connectableAppKeys)}`
        : connectableAppsOnly(snapshot.connectableAppKeys).trimStart();
  const parts = [
    apps,
    renderConnectedAppContextSources(
      snapshot.connectedApps,
      snapshot.connectedAppKeys,
    ),
    webSearchProvidersLine(snapshot.webSearchKeyBackends),
  ].filter(Boolean);
  return parts.length > 0 ? parts.join("\n\n") : null;
}

/**
 * Renders the append-only turn context block carrying connected apps and web
 * search providers. When `update` is true and no resource lines remain, emits
 * an explicit revocation notice so the model learns all access was revoked.
 */
export function renderContextResources(
  snapshot: ContextResourcesSnapshot,
  options: RenderContextResourcesOptions,
): string | null {
  if (options.contextKind === "document") return null;
  const body =
    renderContextResourcesBody(snapshot, options) ??
    (options.update ? REVOKED_CONTEXT_RESOURCES_BODY : null);
  if (!body) return null;
  if (options.update) {
    return `<context-resources-update>
Connected apps and web search providers changed. This complete snapshot replaces any earlier list in this conversation.
${body}
</context-resources-update>`;
  }
  return `<context-resources>
${body}
</context-resources>`;
}

/** Canonical SHA-256 watermark independent of initial vs update wrapper tags. */
export function computeContextResourcesSha256(
  canonicalBody: string,
  options: Pick<RenderContextResourcesOptions, "contextKind" | "tier">,
): string {
  return sha256Hex(
    JSON.stringify([options.contextKind, options.tier, canonicalBody]),
  );
}
