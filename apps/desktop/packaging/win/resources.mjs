// Writes the icon, version information, and long-path-aware manifest into
// Linger.exe (Electron ships its own). Run in the wintool image:
//   node resources.mjs EXE ICO VERSION
import { readFileSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { pathToFileURL } from "node:url";

export const RT_MANIFEST = 24;
export const CREATEPROCESS_MANIFEST_RESOURCE_ID = 1;

const ASM_V3_NS = "urn:schemas-microsoft-com:asm.v3";
const WIN_SETTINGS_2016_NS =
  "http://schemas.microsoft.com/SMI/2016/WindowsSettings";
const LONG_PATH_ELEMENT = `<longPathAware xmlns="${WIN_SETTINGS_2016_NS}">true</longPathAware>`;

function escapeRegex(value) {
  return value.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

function maskXmlComments(xml) {
  return xml.replace(/<!--[\s\S]*?-->/g, (comment) =>
    " ".repeat(comment.length),
  );
}

function insertIntoApplicationElement(xml, searchable, openMatch, prefix) {
  const settingsBlock = `<${prefix}windowsSettings>${LONG_PATH_ELEMENT}</${prefix}windowsSettings>`;
  const openStart = openMatch.index;
  const openEnd = openStart + openMatch[0].length;
  if (openMatch[0].endsWith("/>")) {
    const expandedOpen = `${openMatch[0].slice(0, -2)}>`;
    return `${xml.slice(0, openStart)}${expandedOpen}${settingsBlock}</${prefix}application>${xml.slice(openEnd)}`;
  }
  const closeTag = `</${prefix}application>`;
  const closeIndex = searchable.indexOf(closeTag, openEnd);
  if (closeIndex === -1) {
    throw new Error(`Windows executable manifest is missing ${closeTag}`);
  }
  return `${xml.slice(0, closeIndex)}${settingsBlock}${xml.slice(closeIndex)}`;
}

/**
 * Ensures a Windows application manifest enables <longPathAware>true</longPathAware>
 * while preserving every existing section (trustInfo, compatibility, DPI, etc.).
 * Does not add or alter <activeCodePage>. Idempotent.
 */
export function enableLongPathAwareManifest(manifestXml) {
  const searchable = maskXmlComments(manifestXml);

  const existingElement =
    /<((?:[A-Za-z_][\w.-]*:)?longPathAware)(\b[^>]*)>([^<]*)<\/\1>/.exec(
      searchable,
    );
  if (existingElement) {
    if (existingElement[3].trim() === "true") {
      return manifestXml;
    }
    const start = existingElement.index;
    const end = start + existingElement[0].length;
    const tag = existingElement[1];
    const attrs = existingElement[2];
    return `${manifestXml.slice(0, start)}<${tag}${attrs}>true</${tag}>${manifestXml.slice(end)}`;
  }

  const selfClosingElement =
    /<((?:[A-Za-z_][\w.-]*:)?longPathAware)(\b[^>]*?)\s*\/>/.exec(searchable);
  if (selfClosingElement) {
    const start = selfClosingElement.index;
    const end = start + selfClosingElement[0].length;
    const tag = selfClosingElement[1];
    const attrs = selfClosingElement[2];
    return `${manifestXml.slice(0, start)}<${tag}${attrs}>true</${tag}>${manifestXml.slice(end)}`;
  }

  // Prefer an existing prefixed asm.v3 application element (e.g. Electron's
  // <asmv3:application xmlns:asmv3="urn:schemas-microsoft-com:asm.v3">).
  const prefixPattern = new RegExp(
    `\\bxmlns:([A-Za-z_][\\w.-]*)\\s*=\\s*(["'])${escapeRegex(ASM_V3_NS)}\\2`,
    "g",
  );
  for (const nsMatch of searchable.matchAll(prefixPattern)) {
    const prefix = nsMatch[1];
    const openPattern = new RegExp(
      `<${escapeRegex(prefix)}:application\\b[^>]*>`,
    );
    const openMatch = openPattern.exec(searchable);
    if (openMatch) {
      return insertIntoApplicationElement(
        manifestXml,
        searchable,
        openMatch,
        `${prefix}:`,
      );
    }
  }

  // Next check for an unprefixed <application xmlns="urn:schemas-microsoft-com:asm.v3">,
  // which will not match <compatibility><application>.
  const defaultNsAppPattern = new RegExp(
    `<application\\b[^>]*\\bxmlns\\s*=\\s*(["'])${escapeRegex(ASM_V3_NS)}\\1[^>]*>`,
  );
  const defaultNsAppMatch = defaultNsAppPattern.exec(searchable);
  if (defaultNsAppMatch) {
    return insertIntoApplicationElement(
      manifestXml,
      searchable,
      defaultNsAppMatch,
      "",
    );
  }

  const closingAssembly = searchable.lastIndexOf("</assembly>");
  if (closingAssembly === -1) {
    throw new Error("Windows executable manifest is missing </assembly>");
  }
  const applicationBlock = `<application xmlns="${ASM_V3_NS}"><windowsSettings>${LONG_PATH_ELEMENT}</windowsSettings></application>`;
  return `${manifestXml.slice(0, closingAssembly)}${applicationBlock}${manifestXml.slice(closingAssembly)}`;
}

function toBuffer(bin) {
  if (Buffer.isBuffer(bin)) return bin;
  if (ArrayBuffer.isView(bin)) {
    return Buffer.from(bin.buffer, bin.byteOffset, bin.byteLength);
  }
  return Buffer.from(bin);
}

function toArrayBuffer(buffer) {
  return buffer.buffer.slice(
    buffer.byteOffset,
    buffer.byteOffset + buffer.byteLength,
  );
}

/**
 * Patches embedded RT_MANIFEST (ID 1) entries in-place on a resedit
 * ResourceEntry list, preserving each entry's id, language, and codepage.
 * Fails closed when CREATEPROCESS_MANIFEST_RESOURCE_ID (1) is absent.
 */
export function patchManifestEntries(entries) {
  const targets = entries.filter(
    (entry) =>
      entry.type === RT_MANIFEST &&
      entry.id === CREATEPROCESS_MANIFEST_RESOURCE_ID,
  );
  if (targets.length === 0) {
    throw new Error("Executable has no embedded RT_MANIFEST resource (ID 1)");
  }
  for (const entry of targets) {
    const currentXml = toBuffer(entry.bin).toString("utf8");
    const updatedXml = enableLongPathAwareManifest(currentXml);
    entry.bin = toArrayBuffer(Buffer.from(updatedXml, "utf8"));
  }
  return targets.length;
}

export async function applyExecutableResources(exePath, icoPath, version) {
  // The image installs resedit globally (NODE_PATH), where import alone does
  // not look.
  const require = createRequire(import.meta.url);
  const ResEdit = await import(pathToFileURL(require.resolve("resedit")).href);

  const image = ResEdit.NtExecutable.from(readFileSync(exePath), {
    ignoreCert: true,
  });
  const resources = ResEdit.NtExecutableResource.from(image);
  const icon = ResEdit.Data.IconFile.from(readFileSync(icoPath));
  for (const group of ResEdit.Resource.IconGroupEntry.fromEntries(
    resources.entries,
  ))
    ResEdit.Resource.IconGroupEntry.replaceIconsForResource(
      resources.entries,
      group.id,
      group.lang,
      icon.icons.map((item) => item.data),
    );
  const [info] = ResEdit.Resource.VersionInfo.fromEntries(resources.entries);
  const [major, minor, patch] = version.split(/[.-]/).map(Number);
  info.setFileVersion(major, minor, patch, 0, 1033);
  info.setProductVersion(major, minor, patch, 0, 1033);
  info.setStringValues(
    { lang: 1033, codepage: 1200 },
    {
      CompanyName: "Linger",
      FileDescription: "Linger",
      InternalName: "Linger",
      OriginalFilename: "Linger.exe",
      ProductName: "Linger",
      FileVersion: version,
      ProductVersion: version,
    },
  );
  info.outputToResourceEntries(resources.entries);
  patchManifestEntries(resources.entries);
  resources.outputResource(image);
  writeFileSync(exePath, Buffer.from(image.generate()));
}

if (
  process.argv[1] &&
  import.meta.url === pathToFileURL(path.resolve(process.argv[1])).href
) {
  const [exe, ico, version] = process.argv.slice(2);
  await applyExecutableResources(exe, ico, version);
}
