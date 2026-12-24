import { createContext, useContext, type ReactNode } from "react";
import { createPortal } from "react-dom";

/** Matches PanelTabStrip's right-side control buttons (`Maximize` / `Collapse`). */
export const PANEL_TAB_ACTION_BUTTON_CLASS =
  "flex size-7 shrink-0 items-center justify-center rounded-lg text-muted-foreground transition-colors hover:bg-accent hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring";

export const PanelHeaderActionsContext = createContext<HTMLDivElement | null>(
  null,
);

export function usePanelHeaderActionsSlot(): HTMLDivElement | null {
  return useContext(PanelHeaderActionsContext);
}

/**
 * Portals the active sidebar tab's overflow action trigger into PanelTabStrip's
 * right control cluster, separated from Maximize/Collapse by a hairline divider.
 * Only renders while the owning tab is active (`!hidden`) so kept-alive tabs
 * never stack duplicate buttons.
 */
export function PanelHeaderActionsPortal({
  children,
  hidden = false,
}: {
  children: ReactNode;
  hidden?: boolean;
}) {
  const slot = usePanelHeaderActionsSlot();
  if (hidden || !slot) return null;
  return createPortal(
    <>
      {children}
      <span
        aria-hidden="true"
        className="mx-0.5 h-3.5 w-px shrink-0 bg-border/60"
        data-panel-header-actions-divider=""
      />
    </>,
    slot,
  );
}
