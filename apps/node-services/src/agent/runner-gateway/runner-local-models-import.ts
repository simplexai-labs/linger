import type {
  CapabilityLocalModelsImportFailed,
  CapabilityLocalModelsImportSucceeded,
  DaemonToAgentEnvelope,
  LocalModelDiscoverMode,
  LocalModelImportAction,
  LocalModelImportDiscoverResult,
  LocalModelImportResult,
  LocalModelRelinkResult,
  LocalModelScanRootsResult,
} from "@linger/wire-contracts/runner-gateway/types";
import { logAgentEvent } from "../observability/agent-log.js";
import {
  LocalComputerCapabilityError,
  LocalComputerOfflineError,
} from "./local-computer-management.js";
import {
  rejectRunnerWaiters,
  requireServingOwnerConnection,
  sendAwaitedRunnerCommand,
  type RunnerOwnerCommand,
} from "./runner-command-waiter.js";
import type {
  ConnectedRunner,
  RunnerGatewayContext,
  RunnerGatewayControllers,
} from "./runner-gateway-context.js";
import { RunnerGatewayProtocolError } from "./runner-operation.js";

const DISCOVER_TIMEOUT_MS = 30_000;
const IMPORT_RELINK_TIMEOUT_MS = 45_000;
const ROOTS_TIMEOUT_MS = 15_000;

export class LocalModelImportError extends Error {
  constructor(
    readonly code: string,
    message: string,
    readonly retryable = false,
  ) {
    super(message);
    this.name = "LocalModelImportError";
  }
}

type OwnerCommand = RunnerOwnerCommand;

export interface LocalModelImportDiscoverCommand extends OwnerCommand {
  readonly mode?: LocalModelDiscoverMode;
  readonly path?: string;
  readonly paths?: readonly string[];
  readonly includeTier1?: boolean;
  readonly includeSavedRoots?: boolean;
  readonly sources?: readonly string[];
  readonly maxDepth?: number;
}

export interface LocalModelImportRegisterCommand extends OwnerCommand {
  readonly primaryPath: string;
  readonly mmprojPath?: string;
  readonly displayName?: string;
  readonly sourceTool?: string;
  readonly sourceLabel?: string;
}

export interface LocalModelImportRelinkCommand extends OwnerCommand {
  readonly modelId: string;
  readonly primaryPath: string;
  readonly mmprojPath?: string;
  readonly clearMmproj?: boolean;
}

export interface LocalModelScanRootsCommand extends OwnerCommand {
  readonly op: "list" | "add" | "remove";
  readonly path?: string;
}

type LocalModelsImportOutcome =
  | CapabilityLocalModelsImportSucceeded
  | CapabilityLocalModelsImportFailed;

interface ImportWaiter {
  readonly connection: ConnectedRunner;
  readonly tenantId: string;
  readonly ownerActorId: string;
  readonly action: LocalModelImportAction;
  readonly resolve: (outcome: LocalModelsImportOutcome) => void;
  readonly reject: (error: unknown) => void;
}

export function isLocalModelsImportOutcome(
  envelope: DaemonToAgentEnvelope,
): envelope is LocalModelsImportOutcome {
  return (
    envelope.type === "executed" && envelope.kind === "local_models_import"
  );
}

export class RunnerLocalModelsImport {
  readonly #waiters = new Map<string, ImportWaiter>();

  constructor(
    private readonly context: RunnerGatewayContext,
    private readonly owners: Pick<RunnerGatewayControllers, "connections">,
  ) {}

  async discover(
    command: LocalModelImportDiscoverCommand,
  ): Promise<LocalModelImportDiscoverResult> {
    const outcome = await this.#execute(
      command,
      "discover",
      {
        ...(command.mode ? { mode: command.mode } : {}),
        ...(command.path ? { path: command.path } : {}),
        ...(command.paths && command.paths.length > 0
          ? { paths: [...command.paths] }
          : {}),
        ...(command.includeTier1 !== undefined
          ? { include_tier1: command.includeTier1 }
          : {}),
        ...(command.includeSavedRoots !== undefined
          ? { include_saved_roots: command.includeSavedRoots }
          : {}),
        ...(command.sources && command.sources.length > 0
          ? { sources: [...command.sources] }
          : {}),
        ...(command.maxDepth !== undefined
          ? { max_depth: command.maxDepth }
          : {}),
      },
      DISCOVER_TIMEOUT_MS,
    );
    if (!outcome.discover) {
      throw new LocalModelImportError(
        "LOCAL_IMPORT_FAILED",
        "Local Computer returned no discovery payload",
        false,
      );
    }
    return outcome.discover;
  }

  async importModel(
    command: LocalModelImportRegisterCommand,
  ): Promise<LocalModelImportResult> {
    const outcome = await this.#execute(
      command,
      "import",
      {
        primary_path: command.primaryPath,
        ...(command.mmprojPath ? { mmproj_path: command.mmprojPath } : {}),
        ...(command.displayName ? { display_name: command.displayName } : {}),
        ...(command.sourceTool ? { source_tool: command.sourceTool } : {}),
        ...(command.sourceLabel ? { source_label: command.sourceLabel } : {}),
      },
      IMPORT_RELINK_TIMEOUT_MS,
    );
    if (!outcome.imported) {
      throw new LocalModelImportError(
        "LOCAL_IMPORT_FAILED",
        "Local Computer returned no import result",
        false,
      );
    }
    return outcome.imported;
  }

  async relinkModel(
    command: LocalModelImportRelinkCommand,
  ): Promise<LocalModelRelinkResult> {
    const outcome = await this.#execute(
      command,
      "relink",
      {
        model_id: command.modelId,
        primary_path: command.primaryPath,
        ...(command.mmprojPath ? { mmproj_path: command.mmprojPath } : {}),
        ...(command.clearMmproj ? { clear_mmproj: true } : {}),
      },
      IMPORT_RELINK_TIMEOUT_MS,
    );
    if (!outcome.relinked) {
      throw new LocalModelImportError(
        "LOCAL_IMPORT_FAILED",
        "Local Computer returned no relink result",
        false,
      );
    }
    return outcome.relinked;
  }

  async manageScanRoots(
    command: LocalModelScanRootsCommand,
  ): Promise<LocalModelScanRootsResult> {
    const action: LocalModelImportAction =
      command.op === "add"
        ? "roots_add"
        : command.op === "remove"
          ? "roots_remove"
          : "roots_list";
    const outcome = await this.#execute(
      command,
      action,
      {
        ...(command.path ? { path: command.path } : {}),
      },
      ROOTS_TIMEOUT_MS,
    );
    if (!outcome.roots) {
      throw new LocalModelImportError(
        "LOCAL_IMPORT_FAILED",
        "Local Computer returned no scan roots payload",
        false,
      );
    }
    return outcome.roots;
  }

  receiveOutcome(
    connection: ConnectedRunner,
    envelope: LocalModelsImportOutcome,
  ): void {
    const waiter = this.#waiters.get(envelope.command_id);
    if (!waiter) {
      logAgentEvent("info", "runner.local_models_import.late_outcome", {
        runnerId: connection.runnerId,
        commandId: envelope.command_id,
        action: envelope.action,
        outcome: envelope.outcome,
      });
      return;
    }
    if (
      waiter.connection !== connection ||
      envelope.connection_epoch !== connection.connectionEpoch ||
      envelope.tenant_id !== waiter.tenantId ||
      envelope.owner_actor_id !== waiter.ownerActorId ||
      envelope.action !== waiter.action
    ) {
      throw new RunnerGatewayProtocolError(
        "Local models import outcome identity mismatch",
      );
    }
    this.#waiters.delete(envelope.command_id);
    waiter.resolve(envelope);
  }

  disconnected(connection: ConnectedRunner): void {
    rejectRunnerWaiters(this.#waiters, connection);
  }

  async #execute(
    command: OwnerCommand,
    action: LocalModelImportAction,
    fields: Record<string, unknown>,
    timeoutMs: number,
  ): Promise<CapabilityLocalModelsImportSucceeded> {
    const connection = requireServingOwnerConnection(
      this.owners.connections(),
      command,
    );
    // Positive capability acknowledgement from runner.local_models snapshot:
    // undefined means this Daemon predates execute:local_models_import (never send);
    // false means this Daemon supports the wire kind, but its Kit is missing or older.
    const supported = connection.localModelsSnapshot?.local_import_supported;
    if (supported === undefined) {
      throw new LocalComputerCapabilityError(
        "Local Computer must be updated before importing local models",
      );
    }
    if (supported === false) {
      throw new LocalModelImportError(
        "LOCAL_IMPORT_UNSUPPORTED",
        "Update the localmodels Kit on this Computer to import local models",
        false,
      );
    }

    const outcome = await sendAwaitedRunnerCommand<
      LocalModelsImportOutcome,
      ImportWaiter
    >({
      commandId: this.context.createId(),
      connection,
      command,
      kind: "local_models_import",
      fields: { action, ...fields },
      expiresAt: new Date(this.context.now() + timeoutMs).toISOString(),
      timeoutMs,
      timeoutError: () =>
        new LocalModelImportError(
          "LOCAL_IMPORT_TIMEOUT",
          "Local Computer did not answer the local model import command in time",
          true,
        ),
      waiters: this.#waiters,
      makeWaiter: (resolve, reject) => ({
        connection,
        tenantId: command.tenantId,
        ownerActorId: command.ownerActorId,
        action,
        resolve,
        reject,
      }),
      send: async (envelope) => {
        try {
          await connection.peer.send(envelope);
        } catch (error) {
          throw error instanceof Error
            ? new LocalComputerOfflineError()
            : error;
        }
      },
    });

    if (outcome.outcome === "failed") {
      throw new LocalModelImportError(
        outcome.error.code,
        outcome.error.message,
        outcome.error.retryable,
      );
    }
    return outcome;
  }
}
