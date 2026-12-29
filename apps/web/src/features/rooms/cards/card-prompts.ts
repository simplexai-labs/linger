import { webSearchBackendName } from "@/features/web-search/web-search-backends";
import type { Translate } from "@/i18n/language";

import { isBlankAgentOpeningCard } from "./agent-opening";
import { agentOpeningMessages } from "./agent-opening.messages";
import { cardPromptsMessages as m } from "./card-prompts.messages";
import { connectedAppDisplayName } from "./connected-app-names";
import type { DecisionMessageCard } from "./room-message-card-contract";

/**
 * Formats the display target for a browser or desktop takeover checkpoint,
 * preferring the URL host from `origin` and falling back to `appName`.
 */
export function browserTakeoverTargetSummary(
  origin?: string,
  appName?: string,
): string {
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
 * The heading of a card TeamHub posted for an Agent, worded from its kind and
 * fields so it follows the interface language. A kind this client does not
 * word, or a card without the fields it needs, keeps the title TeamHub sent.
 * `app` is the app's name from the catalog, when the view has loaded it.
 */
export function decisionCardHeading(
  card: DecisionMessageCard,
  t: Translate,
  names: { readonly app?: string } = {},
): string {
  switch (card.kind) {
    case "question":
      if (isBlankAgentOpeningCard(card)) return t(agentOpeningMessages.title);
      break;
    case "provider_key": {
      const appKey = card.provider_key?.app_key;
      return appKey
        ? t(m.providerKeyApp, {
            app: names.app ?? connectedAppDisplayName(appKey),
          })
        : t(m.providerKey);
    }
    case "search_key": {
      const view = card.search_key;
      if (!view) break;
      const backend = webSearchBackendName(view.backend);
      if (!backend) break;
      switch (view.reason) {
        case "missing":
          return t(m.searchKeyMissing, { backend });
        case "rejected":
          return t(m.searchKeyRejected, { backend });
        case "free_limit":
          return view.origin === "suggested"
            ? t(m.searchKeyFreeLimitSuggested, { backend })
            : t(m.searchKeyFreeLimit, { backend });
        case "setup_tip":
          return t(m.searchKeySetupTip);
        case "quota_tip":
          return t(m.searchKeyQuotaTip, { backend });
      }
      break;
    }
    case "web_site_auth":
      if (card.web_site_auth?.site_domain)
        return t(m.webSiteAuth, { site: card.web_site_auth.site_domain });
      break;
    case "browser_takeover": {
      const view = card.browser_takeover;
      if (!view) break;
      switch (view.kind) {
        case "login_required":
          return t(m.browserTakeoverLogin);
        case "captcha":
          return t(m.browserTakeoverCaptcha);
        case "verification":
          return t(m.browserTakeoverVerification);
        default:
          return (view.kind as string) === "user_requested"
            ? t(m.browserTakeoverUserRequested)
            : t(m.browserTakeoverDefault);
      }
    }
    case "room_creation":
      if (card.room_creation?.name)
        return t(m.roomCreation, { name: card.room_creation.name });
      break;
    case "agent_change":
      if (card.agent_change) {
        const { changes } = card.agent_change;
        if (changes.length === 1 && changes[0]?.field === "models")
          return t(m.agentModelSwitch);
        return t(
          card.agent_change.action === "create" ? m.agentCreate : m.agentChange,
          { name: card.agent_change.agent_name },
        );
      }
      break;
  }
  return card.title;
}
