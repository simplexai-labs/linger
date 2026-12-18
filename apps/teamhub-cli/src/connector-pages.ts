import { createHash, randomUUID } from "node:crypto";
import { constants } from "node:fs";
import { mkdir, lstat, open, unlink } from "node:fs/promises";
import path from "node:path";
import {
  ContextRuntimeFileError,
  readExactHostFile,
  type RuntimeFileSnapshot,
} from "./files/host-file-reader.js";
import {
  protectWindowsDirectories,
  replaceHostFile,
  syncHostDirectory,
} from "./files/host-file-system.js";
import { CliError } from "./errors.js";
import {
  record,
  type ConnectorRuntime,
  type Json,
} from "./connector-runtime.js";

const maxBytes = 16 * 1024 * 1024;
async function directory(runtime: ConnectorRuntime): Promise<string> {
  let dir = runtime.context.stateRoot;
  const dirs = [];
  for (const part of [
    ".teamhub",
    "connector-pages",
    createHash("sha256")
      .update(runtime.context.client.config.identityKey)
      .digest("hex"),
  ]) {
    dir = path.join(dir, part);
    await mkdir(dir, { mode: 0o700 }).catch((e: NodeJS.ErrnoException) => {
      if (e.code !== "EEXIST") throw e;
    });
    const info = await lstat(dir);
    if (!info.isDirectory() || info.isSymbolicLink())
      throw new CliError(
        "state_unavailable",
        "The private pagination directory is invalid.",
      );
    dirs.push(dir);
  }
  await protectWindowsDirectories(dirs);
  return dir;
}
async function readSnapshot(
  dir: string,
  page: string,
): Promise<RuntimeFileSnapshot | undefined> {
  const name = page + ".json";
  const signal = new AbortController().signal;
  let retryChanged = true;
  for (;;) {
    try {
      return await readExactHostFile(dir, name, maxBytes, signal);
    } catch (error) {
      if (!(error instanceof ContextRuntimeFileError)) throw error;
      if (error.code !== "changed" || !retryChanged) return undefined;
      // A repair can replace the inode while the pinned reader is opening it.
      retryChanged = false;
    }
  }
}

async function publishSnapshot(
  dir: string,
  page: string,
  bytes: Buffer,
): Promise<void> {
  if ((await readSnapshot(dir, page))?.sha256 === page) return;

  // Publish only complete bytes. A fresh page can replace a damaged snapshot
  // from an interrupted legacy writer without changing the cursor's hash.
  const temporary = path.join(dir, randomUUID() + ".tmp");
  const file = await open(
    temporary,
    constants.O_CREAT |
      constants.O_EXCL |
      constants.O_WRONLY |
      constants.O_NOFOLLOW,
    0o600,
  );
  try {
    try {
      await file.writeFile(bytes);
      await file.sync();
    } finally {
      await file.close();
    }
    // Another writer may have repaired the same hash while this file was syncing.
    if ((await readSnapshot(dir, page))?.sha256 === page) return;
    await replaceHostFile(temporary, path.join(dir, page + ".json"));
    await syncHostDirectory(dir);
  } finally {
    await unlink(temporary).catch(() => undefined);
  }
}

// Some provider tools have no page-size control. Retain unconsumed rows in an
// immutable private snapshot; never hide, skip, or expose their bodies in cursors.
export async function sliceConnectorPage(
  runtime: ConnectorRuntime,
  state: Json,
  limit: number,
  load: () => Promise<{ rows: Json[]; token?: unknown }>,
): Promise<{ rows: Json[]; next?: Json }> {
  let rows: Json[],
    token: unknown,
    offset = 0,
    page: string;
  if (state.page !== undefined) {
    if (
      typeof state.page !== "string" ||
      !/^[a-f0-9]{64}$/u.test(state.page) ||
      !Number.isSafeInteger(state.offset) ||
      Number(state.offset) < 1
    )
      throw new CliError("cursor_mismatch", "Invalid private page cursor.");
    const dir = await directory(runtime);
    const snap = await readSnapshot(dir, state.page);
    if (!snap || snap.sha256 !== state.page)
      throw new CliError(
        "state_unavailable",
        "The saved page is unavailable; restart from the first page without a cursor.",
      );
    const saved = record(
      JSON.parse(Buffer.from(snap.content).toString("utf8")),
    );
    if (
      saved.connection !== runtime.account.connection_id ||
      saved.queryKey !== runtime.pageKey ||
      !Array.isArray(saved.rows)
    )
      throw new CliError(
        "cursor_mismatch",
        "This page belongs to another account.",
      );
    rows = saved.rows.map((x) => record(x));
    token = saved.token;
    offset = Number(state.offset);
    page = state.page;
    if (offset >= rows.length)
      throw new CliError(
        "cursor_mismatch",
        "The saved page offset is invalid.",
      );
  } else {
    const loaded = await load();
    rows = loaded.rows;
    token = loaded.token;
    if (rows.length <= limit) {
      return { rows, ...(token ? { next: { token } } : {}) };
    }
    const bytes = Buffer.from(
      JSON.stringify({
        connection: runtime.account.connection_id,
        queryKey: runtime.pageKey,
        rows,
        token: token ?? null,
      }),
    );
    if (bytes.length > maxBytes)
      throw new CliError(
        "incomplete_response",
        "The provider page is too large to keep for --cursor; use a smaller --limit.",
      );
    page = createHash("sha256").update(bytes).digest("hex");
    const dir = await directory(runtime);
    await publishSnapshot(dir, page, bytes);
  }
  const selected = rows.slice(offset, offset + limit);
  return {
    rows: selected,
    ...(offset + limit < rows.length
      ? { next: { page, offset: offset + limit } }
      : token
        ? { next: { token } }
        : {}),
  };
}
