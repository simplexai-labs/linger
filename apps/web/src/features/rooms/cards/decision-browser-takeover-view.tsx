import {
  Cancel01Icon,
  ComputerIcon,
  Globe02Icon,
  Tick02Icon,
} from "@hugeicons/core-free-icons";

import { Icon, type IconSvgElement } from "@/components/ui/icon";
import type { Message } from "@/i18n/messages";
import { useT } from "@/i18n/use-translation";

import { expiredOutcomeMeta } from "./card-expired-outcome";
import { decisionCardHeading } from "./card-prompts";
import {
  CardActions,
  CardBox,
  CardButton,
  CardDone,
  CardError,
  CardHeader,
  type ReceiptTone,
} from "./card-shell";
import { cardsMessages } from "./cards.messages";
import type {
  DecisionMessageCard,
  DecisionProps,
} from "./room-message-card-contract";
import { useCardDecision } from "./use-card-decision";

function finishedCopyFor(
  card: DecisionMessageCard,
): { icon: IconSvgElement; text: Message<string>; tone: ReceiptTone } | null {
  if (card.status === "answered") {
    if (card.answer?.decision === "skipped") {
      return {
        icon: Cancel01Icon,
        text: cardsMessages.skipped,
        tone: "muted",
      };
    }
    return {
      icon: Tick02Icon,
      text: cardsMessages.done,
      tone: "success",
    };
  }
  if (card.status === "expired") return expiredOutcomeMeta(card);
  return null;
}

function targetSummary(origin?: string, appName?: string): string {
  const raw = origin?.trim();
  if (raw) {
    try {
      const host = new URL(raw).host;
      if (host) return host;
    } catch {
      return raw;
    }
    return raw;
  }
  return appName?.trim() ?? "";
}

/**
 * Displays a browser or computer takeover checkpoint card in the chat stream.
 * The owner can complete the verification on their computer or paired phone
 * and settle the prompt as Done or Skip directly from the card.
 */
export function BrowserTakeoverDecision(props: DecisionProps) {
  const { card, canDecide, submit, submitting, error } = useCardDecision(props);
  const t = useT();
  const view = card.browser_takeover;
  const finished = finishedCopyFor(card);
  const target = targetSummary(view?.origin, view?.app_name);
  const icon = view?.source === "desktop_window" ? ComputerIcon : Globe02Icon;

  return (
    <CardBox
      label={t(cardsMessages.labelBrowserTakeover)}
      role="group"
      context={
        <CardHeader
          icon={<Icon icon={icon} size={18} />}
          iconVariant="system"
          subtitle={target || undefined}
          title={decisionCardHeading(card, t)}
        />
      }
    >
      {!finished ? (
        <p className="mt-2.5 text-xs leading-relaxed text-app-muted">
          {t(cardsMessages.browserTakeoverHint)}
        </p>
      ) : null}
      {finished ? (
        <CardDone
          icon={finished.icon}
          text={t(finished.text)}
          tone={finished.tone}
        />
      ) : null}
      {canDecide ? (
        <CardActions className="mt-3">
          <CardButton
            disabled={submitting}
            onClick={() => {
              void submit({ decision: "done" });
            }}
            tone="primary"
          >
            {t(cardsMessages.done)}
          </CardButton>
          <CardButton
            disabled={submitting}
            onClick={() => {
              void submit({ decision: "skipped" });
            }}
            tone="subtle"
          >
            {t(cardsMessages.skip)}
          </CardButton>
        </CardActions>
      ) : null}
      {canDecide && error ? (
        <div className="mt-1.5">
          <CardError>{error}</CardError>
        </div>
      ) : null}
    </CardBox>
  );
}
