import type { AgentToDaemonEnvelope } from "@linger/wire-contracts/runner-gateway/types";
import {
  RUNNER_GATEWAY_PROTOCOL_VERSION,
  parseAgentToDaemonEnvelope,
} from "@linger/wire-contracts/runner-gateway/validator";
import {
  LocalComputerNotFoundError,
  LocalComputerOfflineError,
} from "./local-computer-management.js";
import { isServingConnection } from "./runner-connections.js";
import type {
  ConnectedRunner,
  RunnerGatewayControllers,
} from "./runner-gateway-context.js";

export interface RunnerOwnerCommand {
  readonly tenantId: string;
  readonly ownerActorId: string;
  readonly computerId: string;
  readonly signal?: AbortSignal;
}

export interface RunnerCommandWaiter<Outcome> {
  readonly connection: ConnectedRunner;
  readonly resolve: (outcome: Outcome) => void;
  readonly reject: (error: unknown) => void;
}

export function requireServingOwnerConnection(
  connections: ReturnType<RunnerGatewayControllers["connections"]>,
  command: RunnerOwnerCommand,
): ConnectedRunner {
  command.signal?.throwIfAborted();
  const connection = connections.getConnection(command.computerId);
  if (!isServingConnection(connection)) {
    throw new LocalComputerOfflineError();
  }
  if (connection.tenantOwners.get(command.tenantId) !== command.ownerActorId) {
    throw new LocalComputerNotFoundError();
  }
  return connection;
}

export function rejectRunnerWaiters<Waiter extends RunnerCommandWaiter<never>>(
  waiters: Map<string, Waiter>,
  connection: ConnectedRunner,
): void {
  for (const [commandId, waiter] of waiters) {
    if (waiter.connection !== connection) continue;
    waiters.delete(commandId);
    waiter.reject(new LocalComputerOfflineError());
  }
}

export async function sendAwaitedRunnerCommand<
  Outcome,
  Waiter extends RunnerCommandWaiter<Outcome>,
>(options: {
  readonly commandId: string;
  readonly connection: ConnectedRunner;
  readonly command: RunnerOwnerCommand;
  readonly kind: string;
  readonly fields: Readonly<Record<string, unknown>>;
  readonly expiresAt: string;
  readonly timeoutMs: number;
  readonly timeoutError: () => Error;
  readonly waiters: Map<string, Waiter>;
  readonly makeWaiter: (
    resolve: (outcome: Outcome) => void,
    reject: (error: unknown) => void,
  ) => Waiter;
  readonly send: (envelope: AgentToDaemonEnvelope) => Promise<void>;
}): Promise<Outcome> {
  const {
    command,
    commandId,
    connection,
    expiresAt,
    fields,
    kind,
    makeWaiter,
    send,
    timeoutError,
    timeoutMs,
    waiters,
  } = options;
  const envelope = parseAgentToDaemonEnvelope({
    ...fields,
    type: "execute",
    kind,
    protocol_version: RUNNER_GATEWAY_PROTOCOL_VERSION,
    command_id: commandId,
    runner_id: command.computerId,
    tenant_id: command.tenantId,
    owner_actor_id: command.ownerActorId,
    connection_epoch: connection.connectionEpoch,
    expires_at: expiresAt,
  });
  let timer: ReturnType<typeof setTimeout> | undefined;
  let onAbort: (() => void) | undefined;
  const signal = command.signal;
  const outcome = new Promise<Outcome>((resolve, reject) => {
    timer = setTimeout(() => reject(timeoutError()), timeoutMs);
    timer.unref();
    onAbort = () => reject(signal?.reason);
    signal?.addEventListener("abort", onAbort, { once: true });
    waiters.set(commandId, makeWaiter(resolve, reject));
  });
  try {
    const [, result] = await Promise.all([send(envelope), outcome]);
    return result;
  } finally {
    clearTimeout(timer);
    if (onAbort) signal?.removeEventListener("abort", onAbort);
    waiters.delete(commandId);
  }
}
