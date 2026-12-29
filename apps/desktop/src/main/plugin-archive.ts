import zlib from "node:zlib";

export const MAX_ZIP_BYTES = 16 * 1024 * 1024;
const MAX_ZIP_ENTRIES = 64;
const MAX_ENTRY_BYTES = 8 * 1024 * 1024;
const MAX_TOTAL_UNCOMPRESSED_BYTES = 24 * 1024 * 1024;

interface ZipFile {
  readonly flags: number;
  readonly method: number;
  readonly expectedCrc: number;
  readonly compressedSize: number;
  readonly uncompressedSize: number;
  readonly externalAttrs: number;
  readonly localHeaderOffset: number;
}

export function readPluginZipEntries(archive: Buffer): Map<string, Buffer> {
  if (archive.length < 22 || archive.length > MAX_ZIP_BYTES) {
    throw new Error(
      "Plugin archive is empty or exceeds the 16 MiB size limit.",
    );
  }
  const minEocdOffset = Math.max(0, archive.length - 65_557);
  let eocdOffset = -1;
  for (let offset = archive.length - 22; offset >= minEocdOffset; offset -= 1) {
    if (archive.readUInt32LE(offset) === 0x06054b50) {
      const commentLength = archive.readUInt16LE(offset + 20);
      if (offset + 22 + commentLength === archive.length) {
        eocdOffset = offset;
        break;
      }
    }
  }
  if (eocdOffset < 0) {
    throw new Error("Selected file is not a valid ZIP archive.");
  }
  const totalEntries = archive.readUInt16LE(eocdOffset + 10);
  const centralDirSize = archive.readUInt32LE(eocdOffset + 12);
  const centralDirOffset = archive.readUInt32LE(eocdOffset + 16);
  if (
    totalEntries === 0xffff ||
    centralDirSize === 0xffffffff ||
    centralDirOffset === 0xffffffff
  ) {
    throw new Error("ZIP64 archives are not supported for plugin bundles.");
  }
  if (centralDirOffset + centralDirSize > eocdOffset) {
    throw new Error("Plugin ZIP central directory is truncated.");
  }

  const files = new Map<string, ZipFile>();
  let cursor = centralDirOffset;

  for (let index = 0; index < totalEntries; index += 1) {
    if (
      cursor + 46 > centralDirOffset + centralDirSize ||
      archive.readUInt32LE(cursor) !== 0x02014b50
    ) {
      throw new Error("Plugin ZIP central directory entry is corrupted.");
    }
    const flags = archive.readUInt16LE(cursor + 8);
    const method = archive.readUInt16LE(cursor + 10);
    const expectedCrc = archive.readUInt32LE(cursor + 16);
    const compressedSize = archive.readUInt32LE(cursor + 20);
    const uncompressedSize = archive.readUInt32LE(cursor + 24);
    const nameLen = archive.readUInt16LE(cursor + 28);
    const extraLen = archive.readUInt16LE(cursor + 30);
    const commentLen = archive.readUInt16LE(cursor + 32);
    const externalAttrs = archive.readUInt32LE(cursor + 38);
    const localHeaderOffset = archive.readUInt32LE(cursor + 42);

    const headerEnd = cursor + 46 + nameLen + extraLen + commentLen;
    if (headerEnd > centralDirOffset + centralDirSize) {
      throw new Error("Plugin ZIP entry header is truncated.");
    }

    const entryName = archive
      .subarray(cursor + 46, cursor + 46 + nameLen)
      .toString("utf8");
    cursor = headerEnd;

    if (
      entryName.length === 0 ||
      entryName.includes("\0") ||
      entryName.includes("\\") ||
      entryName.startsWith("/") ||
      /^[A-Za-z]:/u.test(entryName)
    ) {
      throw new Error("Plugin archive contains an unsafe file path.");
    }
    const segments = entryName.split("/").filter((part) => part.length > 0);
    if (segments.some((part) => part === "." || part === "..")) {
      throw new Error("Plugin archive contains directory traversal segments.");
    }
    if (entryName.endsWith("/")) {
      continue;
    }
    const fileName = segments[segments.length - 1];
    if (
      segments[0] === "__MACOSX" ||
      fileName === ".DS_Store" ||
      fileName?.startsWith("._")
    ) {
      continue;
    }
    if (files.has(segments.join("/"))) {
      throw new Error("Duplicate plugin file.");
    }
    files.set(segments.join("/"), {
      flags,
      method,
      expectedCrc,
      compressedSize,
      uncompressedSize,
      externalAttrs,
      localHeaderOffset,
    });
  }

  const selected = pluginFiles(files);
  if (selected.size > MAX_ZIP_ENTRIES) {
    throw new Error(`Plugin archive exceeds ${MAX_ZIP_ENTRIES} entries.`);
  }
  const entries = new Map<string, Buffer>();
  let totalUncompressed = 0;
  for (const [entryName, file] of selected) {
    const { method, compressedSize, uncompressedSize, localHeaderOffset } =
      file;
    if ((file.flags & 0x01) !== 0) {
      throw new Error("Encrypted ZIP entries are not supported.");
    }
    const unixMode = (file.externalAttrs >>> 16) & 0o170000;
    if (unixMode === 0o120000) {
      throw new Error("Plugin archive must not contain symbolic links.");
    }
    if (uncompressedSize > MAX_ENTRY_BYTES) {
      throw new Error(`File "${entryName}" exceeds the 8 MiB entry limit.`);
    }
    totalUncompressed += uncompressedSize;
    if (totalUncompressed > MAX_TOTAL_UNCOMPRESSED_BYTES) {
      throw new Error("Plugin archive exceeds the 24 MiB uncompressed limit.");
    }

    if (
      localHeaderOffset + 30 > centralDirOffset ||
      archive.readUInt32LE(localHeaderOffset) !== 0x04034b50
    ) {
      throw new Error("Plugin ZIP local file header is invalid.");
    }
    const localNameLen = archive.readUInt16LE(localHeaderOffset + 26);
    const localExtraLen = archive.readUInt16LE(localHeaderOffset + 28);
    const dataStart = localHeaderOffset + 30 + localNameLen + localExtraLen;
    const dataEnd = dataStart + compressedSize;
    if (dataEnd > centralDirOffset) {
      throw new Error("Plugin ZIP entry payload is truncated.");
    }
    const compressed = archive.subarray(dataStart, dataEnd);
    let content: Buffer;
    if (method === 0) {
      if (compressed.length !== uncompressedSize) {
        throw new Error("Stored ZIP entry size mismatch.");
      }
      content = Buffer.from(compressed);
    } else if (method === 8) {
      content = zlib.inflateRawSync(compressed, {
        maxOutputLength: Math.max(1, uncompressedSize),
      });
      if (content.length !== uncompressedSize) {
        throw new Error("Deflated ZIP entry size mismatch.");
      }
    } else {
      throw new Error(`Unsupported ZIP compression method (${method}).`);
    }
    if (zlib.crc32(content) >>> 0 !== file.expectedCrc) {
      throw new Error(`CRC mismatch in "${entryName}".`);
    }
    entries.set(entryName, content);
  }
  return entries;
}

// Matches how published packages are built: documentation, tests and hidden files
// may sit beside a plugin and are never read, counted or installed. Anything else
// stays for the importer to reject, because the plugin may need its code.
function pluginFiles(files: Map<string, ZipFile>): Map<string, ZipFile> {
  const root = withoutSharedFolder(files);
  if (
    root.has("SKILL.md") &&
    !root.has("manifest.json") &&
    ![...root.keys()].some((key) => key.startsWith("skills/"))
  ) {
    // This archive is one Skill, which owns every file.
    return root;
  }
  return new Map(
    [...root].filter(([key]) => {
      const top = key.split("/")[0]!;
      if (top !== key) return !/^(?:docs|tests|\..+)$/u.test(top);
      return (
        key === "SKILL.md" ||
        !/^(?:\..+|.+\.md|(?:readme|changelog|notice|copying|licen[cs]e)(?:-\w+)?(?:\.txt)?)$/iu.test(
          key,
        )
      );
    }),
  );
}

// Strip a single shared top-level folder so both root and folder archives work.
function withoutSharedFolder(files: Map<string, ZipFile>) {
  const keys = [...files.keys()];
  if (keys.length > 0 && keys.every((key) => key.includes("/"))) {
    const firstRoot = keys[0]!.split("/")[0]!;
    if (
      firstRoot !== "skills" &&
      keys.every((key) => key.startsWith(`${firstRoot}/`))
    ) {
      return new Map(
        [...files].map(([key, file]) => [
          key.slice(firstRoot.length + 1),
          file,
        ]),
      );
    }
  }
  return files;
}
