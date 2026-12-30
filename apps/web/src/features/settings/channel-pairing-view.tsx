import { authorizationLink } from "@linger/service-kit";
import type { components } from "@linger/wire-contracts/teamhub-public/types";
import { useEffect, useId, useState } from "react";

import { Button } from "@/components/ui/button";
import { FormFeedback } from "@/components/ui/form-feedback";
import { useTranslation } from "@/i18n/use-translation";
import { writeClipboardText } from "@/lib/clipboard";

import { channelsMessages as messages } from "./channels.messages";
import { QrCodeGraphic } from "./qr-code-graphic";

type Session = components["schemas"]["IMChannelPairingSession"];
type Part = components["schemas"]["IMChannelPairingComponent"];

interface ViewProps {
  session: Session;
  name: string;
  busy: boolean;
  error: string | undefined;
  onEdit: () => void;
  onRefresh: () => void;
  submit: (value: string) => Promise<boolean>;
}

function safeLink(value?: string) {
  return authorizationLink(value, window.location.hostname);
}

// Previous servers expose a single challenge or only the legacy QR field.
function partsFor(session: Session): Part[] {
  const { challenge, status } = session;
  if (challenge?.type === "view") return challenge.components ?? [];
  const parts: Part[] = [];
  const qr = challenge?.type === "qr" ? challenge.value : session.qr_code_url;
  if (qr) parts.push({ type: "qr", value: qr });
  if (challenge?.type === "url" && challenge.value)
    parts.push({ type: "link", value: challenge.value });
  if (status === "need_verify_code") parts.push({ type: "input" });
  return parts;
}

function PairingQr({
  canCopy,
  name,
  value,
}: {
  canCopy: boolean;
  name: string;
  value: string;
}) {
  const { t } = useTranslation();
  const [copied, setCopied] = useState(false);
  useEffect(() => {
    if (!copied) return;
    const timer = window.setTimeout(() => setCopied(false), 2000);
    return () => window.clearTimeout(timer);
  }, [copied]);
  return (
    <>
      <QrCodeGraphic label={t(messages.qrAlt, { name })} value={value} />
      {canCopy && safeLink(value) ? (
        <Button
          tone="ghost"
          size="compact"
          type="button"
          onClick={() =>
            void writeClipboardText(value)
              .then(() => setCopied(true))
              .catch(() => undefined)
          }
        >
          {t(copied ? messages.pairingLinkCopied : messages.pairingCopyLink)}
        </Button>
      ) : null}
    </>
  );
}

function textFor(item: Pick<Part, "label" | "translations">, language: string) {
  return (
    item.translations?.[language] ||
    item.translations?.[language.split("-")[0]!] ||
    item.label
  );
}

function PairingField({
  part,
  busy,
  submit,
  code,
  name,
  error,
  onEdit,
}: Omit<ViewProps, "session" | "onRefresh"> & { part: Part; code: boolean }) {
  const { language, t } = useTranslation();
  const [value, setValue] = useState("");
  const id = useId();
  const select = part.type === "select";
  const label =
    textFor(part, language) ||
    (code
      ? t(messages.pairingNeedVerifyCode, { name })
      : t(select ? messages.pairingChoose : messages.pairingInput));
  const style =
    "h-9 min-w-0 flex-1 rounded-lg border border-border bg-background px-3 text-sm text-foreground placeholder:text-app-placeholder focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring";
  return (
    <form
      className="flex w-full max-w-xs flex-col gap-2"
      onChange={onEdit}
      onSubmit={(event) => {
        event.preventDefault();
        if (!value.trim() || busy) return;
        void submit(part.secret ? value : value.trim()).then((acknowledged) => {
          if (code && acknowledged) setValue("");
        });
      }}
    >
      <label
        htmlFor={id}
        className="text-sm text-foreground [overflow-wrap:anywhere]"
      >
        {label}
      </label>
      <div className="flex gap-2">
        {select ? (
          <select
            id={id}
            className={style}
            value={value}
            disabled={busy}
            onChange={(e) => setValue(e.target.value)}
          >
            <option disabled value="">
              {t(messages.pairingChoose)}
            </option>
            {part.options?.map((option) => (
              <option key={option.value} value={option.value}>
                {textFor(option, language)}
              </option>
            ))}
          </select>
        ) : (
          <input
            id={id}
            className={style}
            autoComplete={code ? "one-time-code" : "off"}
            type={part.secret ? "password" : "text"}
            disabled={busy}
            maxLength={code ? 32 : 512}
            onChange={(e) => setValue(e.target.value)}
            value={value}
            placeholder={
              code ? t(messages.pairingVerifyPlaceholder) : undefined
            }
          />
        )}
        <Button
          className="h-9 px-3"
          type="submit"
          tone="primary"
          size="compact"
          disabled={busy || !value.trim()}
        >
          {t(
            code
              ? busy
                ? messages.pairingVerifySubmitting
                : messages.pairingVerifySubmit
              : messages.pairingContinue,
          )}
        </Button>
      </div>
      {error ? (
        <p className="text-xs text-app-danger" role="alert">
          {error}
        </p>
      ) : null}
    </form>
  );
}

export function ChannelPairingView({
  session,
  onRefresh,
  ...actions
}: ViewProps) {
  const { name, busy, submit, error } = actions;
  const { language, t } = useTranslation();
  const parts = partsFor(session);
  const hasNotice = parts.some((p) => p.type === "notice");
  // An error with nothing to scan, open or answer leaves no other way on.
  const stuck =
    parts.every((p) => p.type === "notice") &&
    parts.some((p) => p.tone === "error");
  return (
    <>
      {parts.map((part, index) => {
        const key = JSON.stringify([session.pairing_id, index, part]);
        const label = textFor(part, language);
        switch (part.type) {
          case "qr":
            return part.value ? (
              <PairingQr
                key={key}
                name={name}
                value={part.value}
                // A local plugin also sends a link when its code can be opened.
                canCopy={
                  !session.provider.startsWith("plugin.") ||
                  parts.some((p) => p.type === "link" && p.value === part.value)
                }
              />
            ) : null;
          case "link": {
            const url = safeLink(part.value);
            return url ? (
              <a
                key={key}
                className="max-w-full rounded-full bg-primary px-4 py-2 text-sm text-primary-foreground [overflow-wrap:anywhere]"
                href={url.href}
                rel="noopener noreferrer"
                target="_blank"
              >
                {t(messages.openBrowser, { host: url.host })}
              </a>
            ) : null;
          }
          case "select":
          case "input":
            return (
              <PairingField
                key={key}
                part={part}
                {...actions}
                code={session.status === "need_verify_code"}
              />
            );
          case "confirm":
          case "notice":
            return (
              <div
                key={key}
                className="flex w-full flex-col items-center gap-3 [overflow-wrap:anywhere]"
              >
                {label ? (
                  part.tone === "error" ? (
                    <FormFeedback tone="danger">{label}</FormFeedback>
                  ) : (
                    <p className="text-sm text-muted-foreground">{label}</p>
                  )
                ) : null}
                {part.value ? (
                  <bdi className="max-w-full text-xl font-semibold tabular-nums">
                    {part.value}
                  </bdi>
                ) : null}
                {part.type === "confirm" ? (
                  <div className="flex flex-row-reverse flex-wrap justify-center gap-2">
                    {part.options?.map((option, i) => (
                      <Button
                        key={option.value}
                        type="button"
                        disabled={busy}
                        tone={i === 0 ? "primary" : "ghost"}
                        onClick={() => void submit(option.value)}
                      >
                        {textFor(option, language)}
                      </Button>
                    ))}
                  </div>
                ) : null}
                {part.type === "confirm" && error ? (
                  <p className="text-xs text-app-danger" role="alert">
                    {error}
                  </p>
                ) : null}
              </div>
            );
        }
      })}
      {!hasNotice &&
      (session.status === "waiting_scan" || session.status === "scanned") ? (
        <p
          className={
            session.status === "scanned"
              ? "text-sm text-foreground"
              : "text-sm text-muted-foreground"
          }
        >
          {t(
            session.status === "scanned"
              ? messages.pairingScanned
              : messages.pairingWaitingScan,
          )}
        </p>
      ) : null}
      {stuck ? (
        <Button
          className="px-3"
          onClick={onRefresh}
          size="compact"
          tone="primary"
          type="button"
        >
          {t(messages.pairingRefresh)}
        </Button>
      ) : null}
    </>
  );
}
