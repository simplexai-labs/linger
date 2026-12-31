import { useQuery } from "@tanstack/react-query";
import { type CSSProperties, type PointerEvent, useState } from "react";

import { SegmentedTabs } from "@/components/ui/segmented-tabs";
import { Skeleton } from "@/components/ui/skeleton";
import { TeamHubError } from "@/features/teamhub/teamhub-error";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import type { TeamHubTokenUsageDay } from "@/features/teamhub/teamhub-types";
import { formatLocale } from "@/i18n/language";
import { useTranslation } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import { tokenUsageQueryOptions } from "./account-profile-queries";
import { accountSettingsMessages } from "./account-settings.messages";
import { SettingsCard, SettingsSection } from "./settings-ui";
import {
  ACTIVITY_WEEKS,
  activityWeeks,
  monthStarts,
} from "./token-activity-data";

type ActivityView = "cumulative" | "daily" | "weekly";

const LEVEL_CLASS_NAMES = [
  "bg-muted",
  "bg-app-token-activity-1",
  "bg-app-token-activity-2",
  "bg-app-token-activity-3",
  "bg-app-token-activity-4",
] as const;

/** Settings › General: how many tokens the Human's Agents used over the past year. */
export function TokenActivitySection({ tenantId }: { tenantId: string }) {
  const { t } = useTranslation();
  const { client } = useTeamHubRuntime();
  const usage = useQuery(tokenUsageQueryOptions(client, tenantId));
  const [view, setView] = useState<ActivityView>("daily");

  // A TeamHub from before this chart has no such route.
  if (usage.error instanceof TeamHubError && usage.error.status === 404) {
    return null;
  }

  return (
    <SettingsSection
      actions={
        <SegmentedTabs
          items={[
            {
              id: "daily",
              label: t(accountSettingsMessages.tokenActivityDaily),
            },
            {
              id: "weekly",
              label: t(accountSettingsMessages.tokenActivityWeekly),
            },
            {
              id: "cumulative",
              label: t(accountSettingsMessages.tokenActivityCumulative),
            },
          ]}
          label={t(accountSettingsMessages.tokenActivityView)}
          onChange={setView}
          value={view}
        />
      }
      hint={t(accountSettingsMessages.tokenActivityHint)}
      title={t(accountSettingsMessages.tokenActivity)}
    >
      <SettingsCard className="p-4" divided={false}>
        {usage.isPending ? (
          <div
            aria-label={t(accountSettingsMessages.loadingTokenActivity)}
            role="status"
          >
            <Skeleton className="h-40 w-full" />
          </div>
        ) : usage.data ? (
          <TokenActivityChart days={usage.data.days} view={view} />
        ) : (
          <p className="text-sm text-muted-foreground" role="alert">
            {t(accountSettingsMessages.tokenActivityUnavailable)}
          </p>
        )}
      </SettingsCard>
    </SettingsSection>
  );
}

function TokenActivityChart({
  days,
  view,
}: {
  days: readonly TeamHubTokenUsageDay[];
  view: ActivityView;
}) {
  const { language, t } = useTranslation();
  const [tip, setTip] = useState<{ style: CSSProperties; text: string }>();
  const locale = formatLocale(language);
  const weeks = activityWeeks(days, new Date());
  const total = weeks.at(-1)!.cumulative;
  const pastYear = weeks.reduce((sum, week) => sum + week.tokens, 0);

  const compact = new Intl.NumberFormat(locale, {
    maximumFractionDigits: 1,
    notation: "compact",
  });
  const dayFormat = new Intl.DateTimeFormat(locale, {
    dateStyle: "medium",
    timeZone: "UTC",
  });
  const monthFormat = new Intl.DateTimeFormat(locale, {
    month: "short",
    timeZone: "UTC",
  });
  const summary =
    view === "cumulative"
      ? t(accountSettingsMessages.tokensInTotal, {
          count: total,
          tokens: compact.format(total),
        })
      : t(accountSettingsMessages.tokensInPastYear, {
          count: pastYear,
          tokens: compact.format(pastYear),
        });

  const weekValues = weeks.map((week) =>
    view === "cumulative" ? week.cumulative : week.tokens,
  );
  const tallest = Math.max(...weekValues, 1);
  const weekTexts = weeks.map((week, index) =>
    t(
      view === "cumulative"
        ? accountSettingsMessages.tokensByWeek
        : accountSettingsMessages.tokensInWeek,
      {
        count: weekValues[index]!,
        date: dayFormat.format(week.days[0]!.date),
        tokens: compact.format(weekValues[index]!),
      },
    ),
  );

  // One tooltip for the whole chart; each mark carries its own text.
  function showTip(event: PointerEvent<HTMLDivElement>) {
    const mark = (event.target as Element).closest<HTMLElement>("[data-tip]");
    if (!mark) {
      setTip(undefined);
      return;
    }
    const chart = event.currentTarget.getBoundingClientRect();
    const rect = mark.firstElementChild!.getBoundingClientRect();
    const left = rect.left + rect.width / 2;
    // Shifted by as much of its width as the mark is along the chart, the
    // tooltip never reaches past either side of it.
    const along = Math.min(Math.max((left - chart.left) / chart.width, 0), 1);
    setTip({
      style: {
        left,
        top: rect.top - 6,
        transform: `translate(${-100 * along}%, -100%)`,
      },
      text: mark.dataset.tip!,
    });
  }

  return (
    <>
      {/* Reversed, so a narrow screen opens at the latest weeks. */}
      <div
        className="flex flex-row-reverse overflow-x-auto"
        onPointerLeave={() => setTip(undefined)}
        onPointerOver={showTip}
      >
        <div aria-label={summary} className="min-w-[640px] flex-1" role="img">
          {view === "daily" ? (
            <div className="grid grid-cols-53">
              {weeks.map((week) => (
                <div key={week.days[0]!.date.getTime()}>
                  {week.days.map((day) => (
                    // The padding is the gap, so no pointer falls between days.
                    <div
                      className="group/day p-[1.5px]"
                      data-tip={t(accountSettingsMessages.tokensOnDay, {
                        count: day.tokens,
                        date: dayFormat.format(day.date),
                        tokens: compact.format(day.tokens),
                      })}
                      key={day.date.getTime()}
                    >
                      <div
                        className={cn(
                          "aspect-square rounded-[3px] group-hover/day:ring-1 group-hover/day:ring-foreground/40",
                          LEVEL_CLASS_NAMES[day.level],
                        )}
                      />
                    </div>
                  ))}
                </div>
              ))}
            </div>
          ) : (
            <div className="grid aspect-[53/7] grid-cols-53 items-stretch">
              {weeks.map((week, index) => (
                <div
                  className="group/week flex items-end px-[1.5px]"
                  data-tip={weekTexts[index]}
                  key={week.days[0]!.date.getTime()}
                >
                  <div
                    className={cn(
                      "min-h-0.5 w-full rounded-t-[3px] group-hover/week:ring-1 group-hover/week:ring-foreground/40",
                      weekValues[index] ? LEVEL_CLASS_NAMES[3] : "bg-muted",
                    )}
                    style={{
                      height: `${(weekValues[index]! / tallest) * 100}%`,
                    }}
                  />
                </div>
              ))}
            </div>
          )}
          <div
            aria-hidden="true"
            className="mt-2 grid grid-cols-53 text-xs text-muted-foreground"
          >
            {monthStarts(weeks).map(({ column, date }) => (
              <span
                className={cn(
                  "row-start-1 whitespace-nowrap",
                  // A label that starts in the last columns would run outside.
                  column > ACTIVITY_WEEKS - 3 && "justify-self-end",
                )}
                key={column}
                style={{ gridColumnStart: column + 1 }}
              >
                {monthFormat.format(date)}
              </span>
            ))}
          </div>
        </div>
      </div>
      {/* The marks answer to a pointer only; this is the same by week. */}
      <ul className="sr-only">
        {weekTexts.map((text, index) =>
          weekValues[index] ? <li key={text}>{text}</li> : null,
        )}
      </ul>
      <div className="mt-3 flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
        <span className="tabular-nums">{summary}</span>
        {view === "daily" ? (
          <span aria-hidden="true" className="flex items-center gap-1">
            {t(accountSettingsMessages.activityLess)}
            {LEVEL_CLASS_NAMES.map((className) => (
              <span
                className={cn("size-2.5 rounded-[3px]", className)}
                key={className}
              />
            ))}
            {t(accountSettingsMessages.activityMore)}
          </span>
        ) : null}
      </div>
      {tip ? (
        <div
          aria-hidden="true"
          className="pointer-events-none fixed z-30 rounded-md bg-primary px-2.5 py-1.5 text-[11px] leading-snug whitespace-nowrap text-primary-foreground shadow-sm"
          style={tip.style}
        >
          {tip.text}
        </div>
      ) : null}
    </>
  );
}
