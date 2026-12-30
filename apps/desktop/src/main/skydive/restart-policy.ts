const DEFAULT_RESTART_BASE_DELAY_MS = 1_000;
const MAX_RESTART_DELAY_MS = 15_000;
const HEALTHY_UPTIME_RESET_MS = 30_000;

export class SkydiveRestartScheduler {
  #attempts = 0;
  #timer: ReturnType<typeof setTimeout> | undefined;

  constructor(private readonly baseDelayMs = DEFAULT_RESTART_BASE_DELAY_MS) {}

  reset(): void {
    this.#attempts = 0;
  }

  noteHealthyUptime(startedAt: number): void {
    if (startedAt > 0 && Date.now() - startedAt >= HEALTHY_UPTIME_RESET_MS) {
      this.#attempts = 0;
    }
  }

  clear(): void {
    if (this.#timer) {
      clearTimeout(this.#timer);
      this.#timer = undefined;
    }
  }

  schedule(options: {
    readonly canRun: () => boolean;
    readonly onScheduled: (attempt: number, delayMs: number) => void;
    readonly onFire: (attempt: number) => void;
  }): void {
    this.clear();
    if (!options.canRun()) return;
    const delayMs = Math.min(
      MAX_RESTART_DELAY_MS,
      this.baseDelayMs * Math.pow(2, Math.min(this.#attempts, 4)),
    );
    this.#attempts += 1;
    const attempt = this.#attempts;
    options.onScheduled(attempt, delayMs);
    this.#timer = setTimeout(() => {
      this.#timer = undefined;
      if (!options.canRun()) return;
      options.onFire(attempt);
    }, delayMs);
    this.#timer.unref?.();
  }
}
