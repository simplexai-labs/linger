import {
  Add01Icon,
  ArrowDown01Icon,
  Cancel01Icon,
  Tick02Icon,
} from "@hugeicons/core-free-icons";
import {
  useEffect,
  useId,
  useRef,
  useState,
  type FormEvent,
  type ReactNode,
} from "react";

import { AutoHeight } from "@/components/ui/auto-height";
import { Button } from "@/components/ui/button";
import { FormFeedback } from "@/components/ui/form-feedback";
import { Icon } from "@/components/ui/icon";
import { ModalDialog } from "@/components/ui/modal-dialog";
import { Spinner } from "@/components/ui/spinner";
import {
  ChannelStatusBadge,
  type ChannelStatusTone,
} from "@/features/settings/channel-card";
import { ChannelBrandIcon } from "@/features/rooms/channel-icon";
import { QrCodeGraphic } from "@/features/settings/qr-code-graphic";
import { commonMessages } from "@/i18n/common.messages";
import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import {
  useDesktopIMessage,
  type DesktopIMessage,
  type DesktopIMessageError,
  type DesktopIMessageStatus,
} from "./desktop-imessage";
import { desktopIMessageMessages } from "./desktop-imessage.messages";

const m = desktopIMessageMessages;
type T = ReturnType<typeof useT>;

const RUNTIME_ERROR = {
  download_failed: m.downloadFailed,
  checksum_mismatch: m.checksumMismatch,
  extract_failed: m.extractFailed,
  executable_missing: m.executableMissing,
} satisfies Record<NonNullable<DesktopIMessageStatus["runtimeError"]>, unknown>;

const BRIDGE_DETAIL = {
  signed_out: m.signedOut,
  no_another_me: m.noAnotherMe,
  other_account: m.otherAccount,
  error: m.unreachable,
} satisfies Partial<Record<DesktopIMessageStatus["bridge"], unknown>>;

const ERROR = {
  invalid_handle: m.invalidHandle,
  too_many_handles: m.tooManyHandles,
  failed: m.failed,
} satisfies Record<DesktopIMessageError, unknown>;

export interface IMessageStatusMeta {
  label?: string;
  pending?: boolean;
  tone: ChannelStatusTone;
  detail?: string;
}

export function iMessageStatusMeta(
  status: DesktopIMessageStatus,
  t: T,
): IMessageStatusMeta {
  if (!status.enabled) {
    return { tone: "neutral" };
  }
  switch (status.bridge) {
    case "running":
      // A bridge that runs only to receive a pairing code reaches nobody yet.
      return status.handles.length > 0
        ? { label: t(m.connected), tone: "success" }
        : { label: t(m.setupNeeded), tone: "warning" };
    case "starting":
      return { label: t(m.connecting), pending: true, tone: "info" };
    case "stopped":
      return { label: t(m.setupNeeded), tone: "warning" };
    case "error":
      return {
        label: t(m.statusAttention),
        tone: "danger",
        detail: t(BRIDGE_DETAIL.error),
      };
    case "signed_out":
    case "no_another_me":
    case "other_account":
      return {
        label: t(m.statusAttention),
        tone: "warning",
        detail: t(BRIDGE_DETAIL[status.bridge]),
      };
  }
}

// Standalone wrapper used by isolated tests and callers outside ChannelsSettingsPage.
export function DesktopIMessageCard() {
  const imessage = useDesktopIMessage();
  if (!imessage?.status) return null;
  return <DesktopIMessageDetail imessage={imessage} status={imessage.status} />;
}

type StepState = "done" | "now" | "later";

interface SetupStep {
  readonly done: boolean;
  readonly title: string;
  readonly detail?: string;
  readonly action?: ReactNode;
}

// The checks still to pass, one at a time: only the first open step offers
// its action, so the next thing to do is always clear.
function SetupSteps({ steps }: { steps: readonly SetupStep[] }) {
  const t = useT();
  const current = steps.findIndex((step) => !step.done);
  if (current === -1) return null;
  return (
    <ol aria-label={t(m.setup)} className="-mx-1">
      {steps.map((step, index) => {
        const state: StepState = step.done
          ? "done"
          : index === current
            ? "now"
            : "later";
        return (
          <li
            aria-current={state === "now" ? "step" : undefined}
            className={cn(
              "flex min-h-12 items-center gap-3 px-1 py-2",
              state === "later" && "opacity-50",
            )}
            key={step.title}
          >
            <span
              className={cn(
                "grid size-6 shrink-0 place-items-center rounded-full text-xs font-semibold tabular-nums",
                state === "done" &&
                  "bg-[var(--app-status-success-surface)] text-app-success",
                state === "now" && "bg-foreground text-background",
                state === "later" && "bg-muted text-muted-foreground",
              )}
            >
              {state === "done" ? (
                <Icon icon={Tick02Icon} size={13} />
              ) : (
                index + 1
              )}
            </span>
            <div className="min-w-0 flex-1">
              <p className="text-sm font-medium text-foreground">
                {step.title}
              </p>
              {state === "now" && step.detail ? (
                <p className="mt-0.5 text-xs text-muted-foreground">
                  {step.detail}
                </p>
              ) : null}
            </div>
            {state === "now" && step.action ? (
              <div className="shrink-0">{step.action}</div>
            ) : null}
          </li>
        );
      })}
    </ol>
  );
}

function setupSteps(
  status: DesktopIMessageStatus,
  imessage: DesktopIMessage,
  t: T,
): SetupStep[] {
  const automationDenied = status.messagesAutomation === "denied";
  return [
    {
      done: status.runtime === "ready",
      title: t(m.component),
      detail:
        status.runtime === "failed"
          ? t(RUNTIME_ERROR[status.runtimeError ?? "download_failed"])
          : undefined,
      action:
        status.runtime === "failed" ? (
          <Button
            onClick={() => imessage.act("retry_install")}
            size="compact"
            tone="subtle"
          >
            {t(m.retry)}
          </Button>
        ) : (
          <Spinner size={14} />
        ),
    },
    {
      done: status.fullDisk === "granted",
      title: t(m.fullDisk),
      detail:
        status.fullDisk === "messagesNotSetUp"
          ? t(m.messagesNotSetUp)
          : undefined,
      action: (
        <Button
          onClick={() => imessage.act("open_full_disk_settings")}
          size="compact"
          tone="subtle"
        >
          {t(m.openSettings)}
        </Button>
      ),
    },
    {
      done: status.messagesAutomation === "granted",
      title: t(m.controlMessages),
      action: (
        <Button
          onClick={() =>
            imessage.act(
              automationDenied
                ? "open_automation_settings"
                : "request_automation",
            )
          }
          size="compact"
          tone="subtle"
        >
          {t(automationDenied ? m.openSettings : m.allow)}
        </Button>
      ),
    },
    {
      done: status.iMessageSignedIn === "yes",
      title: t(m.signInAgentAccount),
    },
  ];
}

// The person texts a one-time code from their iPhone: the QR opens Messages
// addressed to Another Me with the text filled in, and the Mac adds the
// handle it arrives from.
function PairingPanel({
  account,
  imessage,
  onAddManually,
  pairing,
}: {
  account: string;
  imessage: DesktopIMessage;
  onAddManually: () => void;
  pairing: DesktopIMessageStatus["pairing"];
}) {
  const t = useT();
  const [requested, setRequested] = useState(false);
  // One code per visit, even when Strict Mode runs the effect twice.
  const asked = useRef(false);
  useEffect(() => {
    if (pairing || asked.current) return;
    asked.current = true;
    setRequested(true);
    imessage.act("start_pairing");
  }, [imessage, pairing]);

  // Messages lists every address of the account; any one reaches it.
  const address = account.split(" · ")[0];
  const link = pairing
    ? `sms:${address}&body=${encodeURIComponent(
        t(m.pairingText, { code: pairing.code }),
      )}`
    : undefined;
  return (
    <section className="flex flex-col items-center gap-5 text-center sm:flex-row sm:text-left">
      {link ? (
        <QrCodeGraphic
          className="size-40 shrink-0"
          label={t(m.qrAlt)}
          value={link}
        />
      ) : (
        <div className="grid size-40 shrink-0 place-items-center rounded-xl bg-muted">
          {requested ? (
            <Button
              onClick={() => imessage.act("start_pairing")}
              size="compact"
              tone="subtle"
            >
              {t(m.refreshCode)}
            </Button>
          ) : (
            <Spinner size={16} />
          )}
        </div>
      )}
      <div className="min-w-0 flex-1">
        <p className="text-[15px] font-medium text-foreground">
          {t(m.pairingTitle)}
        </p>
        <Button
          className="mt-2 -ml-2.5"
          onClick={onAddManually}
          size="compact"
          tone="ghost"
        >
          {t(m.addManually)}
        </Button>
      </div>
    </section>
  );
}

// Explains, before anything is set up, why Messages on this Mac needs an
// Apple ID of Another Me's own and what that costs the person.
function IMessageIntroDialog({
  onCancel,
  onContinue,
}: {
  onCancel: () => void;
  onContinue: () => void;
}) {
  const t = useT();
  return (
    <ModalDialog
      description={t(m.introBody)}
      footer={
        <>
          <Button onClick={onCancel}>{t(commonMessages.cancel)}</Button>
          <Button data-autofocus="" onClick={onContinue} tone="primary">
            {t(m.continue)}
          </Button>
        </>
      }
      onClose={onCancel}
      size="sm"
      title={t(m.introTitle)}
    >
      {null}
    </ModalDialog>
  );
}

/** Dedicated iMessage channel detail view rendered inside Settings › Channels. */
export function DesktopIMessageDetail({
  defaultAdding = false,
  defaultOpen = false,
  imessage,
  status,
}: {
  /** Show the QR for one more sender right away, as the sidebar's plus asks. */
  defaultAdding?: boolean;
  defaultOpen?: boolean;
  imessage: DesktopIMessage;
  status: DesktopIMessageStatus;
}) {
  const t = useT();
  const [addOpen, setAddOpen] = useState(false);
  // Unfinished setup or pairing starts open, so the next step is in view.
  // Adding another sender applies only to someone who already has one; a
  // first pairing finishing must not start a second one.
  const [initialAdding] = useState(
    () => defaultAdding && status.enabled && status.handles.length > 0,
  );
  const [open, setOpen] = useState(
    () =>
      defaultOpen ||
      (status.enabled && (status.handles.length === 0 || !status.ready)),
  );
  const bodyId = useId();
  const [introOpen, setIntroOpen] = useState(false);
  const statusMeta = iMessageStatusMeta(status, t);
  const generalError =
    imessage.error === "failed" ? t(ERROR.failed) : undefined;
  const handleError =
    imessage.error === "invalid_handle" || imessage.error === "too_many_handles"
      ? t(ERROR[imessage.error])
      : undefined;
  const steps = setupSteps(status, imessage, t);
  const setUp = steps.every((step) => step.done);
  const account = status.iMessageAccount;
  const ownAccount =
    account !== undefined &&
    status.handles.some(
      (handle) => handle.toLowerCase() === account.toLowerCase(),
    );

  const notice =
    statusMeta.detail || generalError || ownAccount ? (
      <div className="space-y-2">
        {ownAccount ? (
          <FormFeedback tone="danger">{t(m.ownAccount)}</FormFeedback>
        ) : null}
        {statusMeta.detail ? (
          <FormFeedback tone={statusMeta.tone === "danger" ? "danger" : "info"}>
            {statusMeta.detail}
          </FormFeedback>
        ) : null}
        {generalError ? (
          <FormFeedback tone="danger">{generalError}</FormFeedback>
        ) : null}
      </div>
    ) : undefined;

  function toggle() {
    if (status.enabled) {
      setOpen(false);
      void imessage.set({ enabled: false });
    } else if (status.handles.length === 0) setIntroOpen(true);
    else {
      setOpen(true);
      void imessage.set({ enabled: true });
    }
  }

  return (
    <section className="rounded-2xl bg-card shadow-outline">
      <div className="flex items-center gap-3 px-4 py-3.5">
        <button
          aria-controls={bodyId}
          aria-expanded={open}
          className="flex min-w-0 flex-1 items-center gap-3.5 rounded-lg text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
          onClick={() => setOpen((current) => !current)}
          type="button"
        >
          <span
            className={cn(
              "shrink-0 transition-opacity duration-150 motion-reduce:transition-none",
              !status.enabled && "opacity-65",
            )}
          >
            <ChannelBrandIcon channel="imessage" size={36} />
          </span>
          <span className="min-w-0 flex-1">
            <span className="block truncate text-[15px] font-medium text-foreground">
              {t(m.label)}
            </span>
            {status.enabled && account ? (
              <span className="mt-0.5 block truncate text-xs text-muted-foreground">
                {account}
              </span>
            ) : null}
          </span>
        </button>
        {statusMeta.label ? (
          <ChannelStatusBadge
            label={statusMeta.label}
            pending={statusMeta.pending}
            tone={statusMeta.tone}
          />
        ) : null}
        <input
          aria-label={t(m.useIMessage)}
          checked={status.enabled}
          className="agent-connector-switch"
          disabled={imessage.pending}
          onChange={toggle}
          role="switch"
          type="checkbox"
        />
        <button
          aria-controls={bodyId}
          aria-expanded={open}
          aria-label={t(m.label)}
          className="flex size-7 shrink-0 items-center justify-center rounded-md text-muted-foreground/60 transition-colors hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
          onClick={() => setOpen((current) => !current)}
          tabIndex={-1}
          type="button"
        >
          <Icon
            className={cn(
              "transition-transform duration-150 motion-reduce:transition-none",
              open ? "rotate-0" : "-rotate-90",
            )}
            icon={ArrowDown01Icon}
            size={14}
          />
        </button>
      </div>

      <AutoHeight open={open && status.enabled}>
        <div className="flex flex-col gap-6 px-4 pt-1 pb-5" id={bodyId}>
          {notice}
          {status.enabled && !setUp ? <SetupSteps steps={steps} /> : null}

          {status.enabled && setUp && status.handles.length === 0 ? (
            account ? (
              <PairingPanel
                account={account}
                imessage={imessage}
                onAddManually={() => setAddOpen(true)}
                pairing={status.pairing}
              />
            ) : (
              <Button
                className="self-start"
                onClick={() => setAddOpen(true)}
                size="compact"
                tone="subtle"
              >
                {t(m.addManually)}
              </Button>
            )
          ) : null}

          {status.enabled && status.handles.length > 0 ? (
            <IMessageSenders
              defaultAdding={initialAdding}
              imessage={imessage}
              status={status}
            />
          ) : null}
        </div>
      </AutoHeight>

      {introOpen ? (
        <IMessageIntroDialog
          onCancel={() => setIntroOpen(false)}
          onContinue={() => {
            setIntroOpen(false);
            setOpen(true);
            void imessage.set({ enabled: true });
          }}
        />
      ) : null}

      {addOpen && status.enabled ? (
        <IMessageAddHandleDialog
          error={handleError}
          handles={status.handles}
          imessage={imessage}
          onClose={() => setAddOpen(false)}
        />
      ) : null}
    </section>
  );
}

/**
 * The handles that can text Another Me, each removable, and Add sender, which
 * shows a fresh QR for one more device. Shared by Settings › iMessage and an
 * iMessage Room's settings panel.
 */
export function IMessageSenders({
  defaultAdding = false,
  imessage,
  status,
}: {
  defaultAdding?: boolean;
  imessage: DesktopIMessage;
  status: DesktopIMessageStatus;
}) {
  const t = useT();
  const account = status.iMessageAccount;
  const [addOpen, setAddOpen] = useState(false);
  const [adding, setAdding] = useState(defaultAdding);
  // A new handle ends adding; the QR folds back into the list.
  const [handleCount, setHandleCount] = useState(status.handles.length);
  if (handleCount !== status.handles.length) {
    setHandleCount(status.handles.length);
    if (status.handles.length > handleCount) setAdding(false);
  }
  const handleError =
    imessage.error === "invalid_handle" || imessage.error === "too_many_handles"
      ? t(ERROR[imessage.error])
      : undefined;
  return (
    <>
      <section aria-label={t(m.handlesLabel)}>
        <h2 className="mb-1 text-xs font-medium text-muted-foreground">
          {t(m.handlesLabel)}
        </h2>
        <ul className="-mx-1">
          {status.handles.map((handle) => (
            <li
              className="flex min-h-10 items-center justify-between gap-3 px-1"
              key={handle}
            >
              <span className="min-w-0 truncate text-sm text-foreground">
                {handle}
              </span>
              <Button
                aria-label={t(m.removeHandle, { handle })}
                data-voice-risk="never"
                disabled={imessage.pending}
                onClick={() =>
                  void imessage.set({
                    handles: status.handles.filter((item) => item !== handle),
                  })
                }
                size="compactIcon"
                tone="ghost"
              >
                <Icon icon={Cancel01Icon} size={13} />
              </Button>
            </li>
          ))}
        </ul>
        {adding && account ? (
          <div className="mt-3">
            <PairingPanel
              account={account}
              imessage={imessage}
              onAddManually={() => setAddOpen(true)}
              pairing={status.pairing}
            />
          </div>
        ) : (
          <Button
            className="mt-1 -ml-2.5"
            data-voice-risk="never"
            onClick={() => (account ? setAdding(true) : setAddOpen(true))}
            size="compact"
            tone="ghost"
          >
            <Icon icon={Add01Icon} size={13} />
            {t(m.addSender)}
          </Button>
        )}
      </section>
      {addOpen ? (
        <IMessageAddHandleDialog
          error={handleError}
          handles={status.handles}
          imessage={imessage}
          onClose={() => setAddOpen(false)}
        />
      ) : null}
    </>
  );
}

function IMessageAddHandleDialog({
  error,
  handles,
  imessage,
  onClose,
}: {
  error?: string;
  handles: readonly string[];
  imessage: DesktopIMessage;
  onClose: () => void;
}) {
  const t = useT();
  const [draft, setDraft] = useState("");
  const hasDraft = Boolean(draft.trim());

  async function add(event: FormEvent) {
    event.preventDefault();
    if (!hasDraft) return;
    if (await imessage.set({ handles: [...handles, draft] })) onClose();
  }

  return (
    <ModalDialog
      closeOnBackdrop
      description={t(m.handlesHint)}
      onClose={onClose}
      size="sm"
      title={t(m.addNumber)}
    >
      <form
        className="space-y-2 px-5 pt-2 pb-5"
        onSubmit={(event) => void add(event)}
      >
        <div className="flex items-center gap-2">
          <input
            aria-label={t(m.handleInput)}
            className="h-9 min-w-0 flex-1 rounded-md border border-border bg-background px-3 text-sm text-foreground placeholder:text-app-placeholder transition-colors focus:border-foreground/25 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
            data-autofocus=""
            onChange={(event) => setDraft(event.target.value)}
            placeholder={t(m.handlePlaceholder)}
            value={draft}
          />
          <Button
            disabled={imessage.pending || !hasDraft}
            size="compact"
            tone={hasDraft ? "primary" : "subtle"}
            type="submit"
          >
            {t(m.add)}
          </Button>
        </div>
        {error ? (
          <p className="text-xs text-app-danger" role="alert">
            {error}
          </p>
        ) : null}
      </form>
    </ModalDialog>
  );
}
