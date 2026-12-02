import type { Logger } from "./log.js";
import type { StopReason } from "./modules.js";

export interface ShutdownControllerOptions {
  readonly prepareQuit: () => void;
  // Best-effort pre-shutdown hook (such as ReleaseOrchestrator.prepareShutdown)
  // awaited before ModuleHost.stop().
  readonly prepareShutdown?: () => Promise<void>;
  // Runs bounded local-service teardown after ModuleHost.stop("quit") finishes
  // so it is not capped by ModuleHost's per-module stop timeout.
  readonly stopLocalServicesOnQuit?: () => Promise<void>;
  // Synchronously starts detached local-service teardown during OS session end
  // (Windows WM_ENDSESSION) before the OS can terminate the process.
  readonly stopLocalServicesNow: () => void;
  readonly stopHost: (reason: StopReason) => Promise<void>;
  readonly destroySessionWindow?: () => void;
  readonly relaunch: () => void | Promise<void>;
  readonly exit: (code: number) => void;
  readonly log: Logger;
}

// Coordinates Electron quit, update/relaunch handoffs, reopen-during-quit
// requests, and OS session-end / logoff shutdowns so local services and local
// models stop cleanly on user quit and OS logoff while staying warm across
// updates and relaunches.
export class DesktopShutdownController {
  readonly #options: ShutdownControllerOptions;
  #quitting = false;
  #relaunch = false;
  #updating = false;
  #replacing = false;
  #sessionEnding = false;

  constructor(options: ShutdownControllerOptions) {
    this.#options = options;
  }

  isQuitting(): boolean {
    return this.#quitting;
  }

  markRelaunch(): void {
    this.#relaunch = true;
  }

  markUpdating(): void {
    this.#updating = true;
  }

  markReplacing(): void {
    this.#replacing = true;
    this.#relaunch = false;
  }

  // Reopening or activating during explicit Quit's bounded teardown must not
  // create a broken SetupWindow (after app:// unregistered) or silently drop
  // the user's launch; schedule a clean relaunch once teardown finishes.
  requestReopenDuringQuit(): void {
    if (
      this.#quitting &&
      !this.#replacing &&
      !this.#updating &&
      !this.#sessionEnding
    ) {
      this.#relaunch = true;
    }
  }

  onBeforeQuit(event: { preventDefault(): void }): void {
    // Always hold Electron's quit until our active teardown calls exit(0),
    // even if a second before-quit arrives while shutdown is already running.
    event.preventDefault();
    if (this.#quitting) return;
    this.#quitting = true;
    this.#options.prepareQuit();
    // Setup and the uninstaller stop the services and the local models
    // themselves right after --quit; a stop from here would race theirs.
    const stopReason: StopReason =
      this.#relaunch || this.#updating || this.#replacing ? "update" : "quit";
    void this.#runPrepareShutdown()
      .then(() => this.#options.stopHost(stopReason))
      .then(async () => {
        if (stopReason === "quit") {
          await this.#options.stopLocalServicesOnQuit?.();
        }
      })
      .catch((error: unknown) => {
        this.#options.log.warn("desktop.shutdown_failed", {
          reason: stopReason,
          error: String(error),
        });
      })
      .finally(async () => {
        this.#options.destroySessionWindow?.();
        if (this.#relaunch) {
          try {
            await this.#options.relaunch();
          } catch (error) {
            this.#options.log.error("desktop.relaunch_failed", {
              error: String(error),
            });
          }
        }
        this.#options.exit(0);
      });
  }

  // Handles Windows session-end (WM_ENDSESSION), where Electron never emits
  // before-quit. Spawns detached local-service teardown synchronously before
  // awaiting module teardown so Windows cannot terminate the app before the
  // stop helper launches.
  onSessionEnd(reasons?: readonly string[]): void {
    if (this.#quitting) return;
    this.#quitting = true;
    this.#sessionEnding = true;
    this.#options.prepareQuit();
    this.#options.log.info("desktop.session_end", {
      ...(reasons && reasons.length > 0 ? { reasons: [...reasons] } : {}),
    });
    this.#options.stopLocalServicesNow();
    void this.#runPrepareShutdown()
      .then(() => this.#options.stopHost("logout"))
      .catch((error: unknown) => {
        this.#options.log.warn("desktop.shutdown_failed", {
          reason: "logout",
          error: String(error),
        });
      })
      .finally(() => {
        this.#options.destroySessionWindow?.();
        this.#options.exit(0);
      });
  }

  async #runPrepareShutdown(): Promise<void> {
    if (!this.#options.prepareShutdown) return;
    try {
      await this.#options.prepareShutdown();
    } catch (error) {
      this.#options.log.warn("release_orchestrator.prepare_shutdown_failed", {
        error: String(error),
      });
    }
  }
}
