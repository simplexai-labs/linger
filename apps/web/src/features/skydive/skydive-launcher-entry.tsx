import {
  Alert02Icon,
  ArrowRight01Icon,
  StopIcon,
} from "@hugeicons/core-free-icons";
import { useCallback, useEffect, useState } from "react";
import { createPortal } from "react-dom";
import { useNavigate, useParams } from "react-router";

import { Button } from "@/components/ui/button";
import { Icon } from "@/components/ui/icon";
import { ModalDialog } from "@/components/ui/modal-dialog";
import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import { SkydiveBrandIcon } from "./skydive-brand-icon";
import {
  getSkydiveDesktopBridge,
  type SkydiveModelRequiredEvent,
  type SkydiveStatus,
} from "./skydive-bridge";
import { skydiveSettingsMessages as m } from "./skydive-settings.messages";

/**
 * Left Space Rail Skydive launcher entry mounted beside `<DesktopUpdateEntry />`.
 * Renders nothing in plain browser sessions or on Linux.
 */
export function SkydiveLauncherEntry() {
  const t = useT();
  const navigate = useNavigate();
  const { tenantId = "" } = useParams();
  const { bridge } = getSkydiveDesktopBridge();
  const [status, setStatus] = useState<SkydiveStatus>();
  const [pending, setPending] = useState(false);
  const [modelRequired, setModelRequired] =
    useState<SkydiveModelRequiredEvent | null>(null);

  useEffect(() => {
    if (!bridge) return;
    let active = true;
    void bridge
      .getStatus()
      .then((next) => {
        if (active) setStatus(next);
      })
      .catch(() => undefined);
    const off = bridge.onStatus((next) => {
      if (!active) return;
      setStatus(next);
      if (next.modelStatus === "ready") {
        setModelRequired(null);
      }
    });
    return () => {
      active = false;
      off();
    };
  }, [bridge]);

  const isAvailable = Boolean(status?.available);
  useEffect(() => {
    if (!bridge?.onModelRequired || !isAvailable) {
      return;
    }
    return bridge.onModelRequired((event) => {
      setModelRequired(event);
    });
  }, [bridge, isAvailable]);

  const handleClick = useCallback(() => {
    if (!bridge || !status || pending) return;
    setPending(true);
    const run = async () => {
      if (status.state === "working") {
        setStatus(await bridge.stop());
        return;
      }
      if (status.state === "visible" && bridge.hide) {
        setStatus(await bridge.hide());
        return;
      }
      if (status.modelStatus === "MODEL_NOT_CONFIGURED") {
        const fresh = await bridge.getStatus().catch(() => status);
        setStatus(fresh);
        if (fresh.state === "working") {
          setStatus(await bridge.stop());
          return;
        }
        if (fresh.state === "visible" && bridge.hide) {
          setStatus(await bridge.hide());
          return;
        }
        if (fresh.modelStatus === "MODEL_NOT_CONFIGURED") {
          setModelRequired({
            localVisionInstalled: Boolean(fresh.localVisionAvailable),
          });
          return;
        }
      }
      const next = await bridge.openTrigger();
      setStatus(next);
      if (next.modelStatus === "MODEL_NOT_CONFIGURED") {
        setModelRequired({
          localVisionInstalled: Boolean(next.localVisionAvailable),
        });
      }
    };
    void run()
      .catch(() => undefined)
      .finally(() => setPending(false));
  }, [bridge, pending, status]);

  if (!bridge || !status?.available) return null;

  const isWorking = status.state === "working";
  const isVisible = status.state === "visible";
  const needsModelSetup = status.modelStatus === "MODEL_NOT_CONFIGURED";
  const label = isWorking
    ? t(m.launcherStop)
    : isVisible
      ? t(m.launcherHide)
      : needsModelSetup
        ? t(m.launcherSetupRequired)
        : t(m.launcherOpen);

  const handleOpenSkydiveSettings = () => {
    setModelRequired(null);
    if (tenantId) {
      void navigate(`/t/${tenantId}/settings/skydive`);
    }
  };

  return (
    <div
      aria-label={t(m.launcherGroupLabel)}
      className="flex flex-col items-center"
      role="group"
    >
      <button
        aria-label={label}
        className={cn(
          "relative inline-flex size-7 shrink-0 items-center justify-center rounded-[8px] bg-card text-foreground shadow-outline transition-colors hover:bg-muted focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none disabled:pointer-events-none disabled:opacity-50",
          status.lastError
            ? "ring-1 ring-app-danger"
            : isWorking && "ring-1 ring-app-info",
        )}
        data-skydive-launcher=""
        data-state={status.state}
        disabled={pending}
        onClick={handleClick}
        title={status.lastError ? `${label}: ${status.lastError}` : label}
        type="button"
      >
        {isWorking ? (
          <Icon icon={StopIcon} size={14} />
        ) : (
          <SkydiveBrandIcon className="size-4" />
        )}
        {status.lastError ? (
          <span
            aria-hidden="true"
            className="absolute -top-0.5 -right-0.5 size-2 rounded-full bg-app-danger ring-2 ring-app-sidebar"
          />
        ) : isWorking || isVisible ? (
          <span
            aria-hidden="true"
            className={cn(
              "absolute -top-0.5 -right-0.5 size-2 rounded-full ring-2 ring-app-sidebar",
              isWorking
                ? "animate-pulse bg-app-info motion-reduce:animate-none"
                : "bg-app-success",
            )}
          />
        ) : needsModelSetup ? (
          <span
            aria-hidden="true"
            className="absolute -top-0.5 -right-0.5 size-2 rounded-full bg-app-warning ring-2 ring-app-sidebar"
          />
        ) : null}
        <span className="sr-only">{label}</span>
      </button>

      {modelRequired && typeof document !== "undefined"
        ? createPortal(
            <ModalDialog
              closeOnBackdrop
              footer={
                <>
                  <Button
                    onClick={() => setModelRequired(null)}
                    size="compact"
                    tone="ghost"
                  >
                    {t(m.modelRequiredLater)}
                  </Button>
                  {tenantId ? (
                    <Button
                      data-autofocus
                      onClick={handleOpenSkydiveSettings}
                      size="compact"
                      tone="primary"
                    >
                      <span>{t(m.modelRequiredOpenSkydive)}</span>
                      <Icon icon={ArrowRight01Icon} size={13} />
                    </Button>
                  ) : null}
                </>
              }
              onClose={() => setModelRequired(null)}
              size="sm"
              title={t(
                modelRequired.localVisionInstalled
                  ? m.modelRequiredLocalTitle
                  : m.modelRequiredTitle,
              )}
            >
              <div className="space-y-3">
                <div className="flex items-start gap-3 rounded-xl bg-app-surface-soft px-3.5 py-3">
                  <span
                    aria-hidden="true"
                    className="mt-0.5 flex size-6 shrink-0 items-center justify-center rounded-full bg-[var(--app-status-warning-surface)] text-app-warning"
                  >
                    <Icon icon={Alert02Icon} size={13} />
                  </span>
                  <p className="text-xs leading-5 text-foreground">
                    {t(
                      modelRequired.localVisionInstalled
                        ? m.modelRequiredLocalDescription
                        : m.modelRequiredDescription,
                    )}
                  </p>
                </div>
                <p className="text-xs leading-5 text-muted-foreground">
                  {t(m.modelRequiredHint)}
                </p>
              </div>
            </ModalDialog>,
            document.body,
          )
        : null}
    </div>
  );
}
