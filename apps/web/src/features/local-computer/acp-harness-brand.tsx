import type {
  TeamHubAcpPluginCapability,
  TeamHubLocalComputer,
  TeamHubLocalComputerAcpHarness,
} from "@/features/teamhub/teamhub-types";
import { cn } from "@/lib/cn";

import acpFallbackLogo from "./runtime-logos/acp.svg";

/**
 * Encodes a sanitized static SVG string into an isolated `data:image/svg+xml`
 * URL safe for `<img src>` (which never executes scripts or external fetches).
 */
export function sanitizeClientSvgDataUrl(
  iconSvg: string | undefined | null,
): string | undefined {
  if (typeof iconSvg !== "string") return undefined;
  const trimmed = iconSvg.trim();
  if (trimmed.length === 0 || trimmed.length > 16_384) return undefined;
  const lower = trimmed.toLowerCase();
  if (
    !lower.startsWith("<svg") ||
    !lower.endsWith("</svg>") ||
    lower.includes("<script") ||
    lower.includes("<foreignobject") ||
    lower.includes("javascript:") ||
    /\bon[a-z]+\s*=/iu.test(trimmed)
  ) {
    return undefined;
  }
  return `data:image/svg+xml;utf8,${encodeURIComponent(trimmed)}`;
}

export function AcpPluginLogo({
  active = true,
  className,
  iconSvg,
  size = 18,
}: {
  active?: boolean;
  className?: string;
  iconSvg?: string | null;
  size?: number;
}) {
  const src = sanitizeClientSvgDataUrl(iconSvg) ?? acpFallbackLogo;
  return (
    <img
      alt=""
      aria-hidden
      className={cn(
        "shrink-0 object-contain transition-[filter,opacity] duration-150",
        !active && "opacity-45 grayscale",
        className,
      )}
      height={size}
      src={src}
      width={size}
    />
  );
}

export function splitAcpHarnessModelId(
  modelId: string | undefined | null,
): { readonly harnessId: string; readonly rawModel: string } | undefined {
  if (!modelId) return undefined;
  const trimmed = modelId.trim();
  const slashIndex = trimmed.indexOf("/");
  if (slashIndex <= 0 || slashIndex >= trimmed.length - 1) return undefined;
  return {
    harnessId: trimmed.slice(0, slashIndex),
    rawModel: trimmed.slice(slashIndex + 1),
  };
}

export function stripHarnessPrefixFromModelLabel(
  label: string,
  harnessName: string,
): string {
  const trimmedName = harnessName.trim();
  if (!trimmedName) return label;
  for (const separator of [" \u00b7 ", " - ", ": "]) {
    const prefix = `${trimmedName}${separator}`;
    if (label.startsWith(prefix)) {
      return label.slice(prefix.length).trim() || label;
    }
  }
  return label;
}

export function resolveAcpPluginCapabilities(
  harness: Pick<TeamHubLocalComputerAcpHarness, "capabilities">,
): readonly TeamHubAcpPluginCapability[] {
  return harness.capabilities && harness.capabilities.length > 0
    ? harness.capabilities
    : ["runtime"];
}

export function hasAcpRuntimeCapability(
  harness: Pick<TeamHubLocalComputerAcpHarness, "capabilities">,
): boolean {
  return resolveAcpPluginCapabilities(harness).includes("runtime");
}

export function resolveAgentAcpHarness(
  computer: Pick<TeamHubLocalComputer, "acp_harnesses"> | undefined,
  runtimeType: string | undefined,
  modelId: string | undefined | null,
): TeamHubLocalComputerAcpHarness | undefined {
  if (runtimeType !== "acp") return undefined;
  const harnesses = (computer?.acp_harnesses ?? []).filter(
    hasAcpRuntimeCapability,
  );
  if (harnesses.length === 0) return undefined;
  const parsed = splitAcpHarnessModelId(modelId);
  if (parsed) {
    return harnesses.find((item) => item.id === parsed.harnessId);
  }
  return (
    harnesses.find((item) => item.enabled && item.status === "ready") ??
    harnesses.find((item) => item.enabled) ??
    harnesses[0]
  );
}
