// Generates deterministic Windows COFF resource (.syso) files that embed a
// minimal application manifest enabling <longPathAware>true</longPathAware>
// for shipped Go Windows binaries. Go's linker picks up *_windows_<arch>.syso
// automatically when compiling for Windows and ignores them on other OSes.
//
//   node scripts/generate-win-manifest-syso.mjs           # regenerate .syso files
//   node scripts/generate-win-manifest-syso.mjs --check   # verify checked-in bytes
import { readFile, writeFile } from "node:fs/promises";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const repositoryRoot = path.resolve(
  path.dirname(fileURLToPath(import.meta.url)),
  "..",
);

// Standard Win32 manifest with asInvoker (no UAC virtualization), Windows 10/11
// compatibility GUID, and longPathAware=true. Deliberately omits activeCodePage
// so console/ANSI codepage behavior stays unchanged.
export const WINDOWS_LONG_PATH_MANIFEST_XML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
  <trustInfo xmlns="urn:schemas-microsoft-com:asm.v3">
    <security>
      <requestedPrivileges>
        <requestedExecutionLevel level="asInvoker" uiAccess="false"/>
      </requestedPrivileges>
    </security>
  </trustInfo>
  <compatibility xmlns="urn:schemas-microsoft-com:compatibility.v1">
    <application>
      <supportedOS Id="{8e0f7a12-bfb3-4fe8-b9a5-48fd50a15a9a}"/>
    </application>
  </compatibility>
  <application xmlns="urn:schemas-microsoft-com:asm.v3">
    <windowsSettings>
      <longPathAware xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">true</longPathAware>
    </windowsSettings>
  </application>
</assembly>
`;

export const GO_WINDOWS_MANIFEST_TARGETS = Object.freeze([
  "apps/computer/local-daemon/cmd/linger-computer-daemon",
  "apps/computer/local-daemon/cmd/linger-computer",
  "apps/computer/local-daemon/cmd/linger-computer-launcher",
  "apps/computer/local-daemon/cmd/linger-pi-launcher",
  "apps/computer/local-daemon/cmd/linger-teamhub-launcher",
  "apps/teamhub/cmd/teamhub",
  "apps/teamhub/cmd/migrate",
  "apps/teamhub/cmd/account",
]);

export const GO_WINDOWS_ARCHS = Object.freeze(["amd64", "arm64"]);

const ARCH_SPEC = Object.freeze({
  amd64: { machine: 0x8664, addr32nbReloc: 0x0003 },
  arm64: { machine: 0xaa64, addr32nbReloc: 0x0002 },
});

const RT_MANIFEST = 24;
const CREATEPROCESS_MANIFEST_RESOURCE_ID = 1;
const LANG_EN_US = 1033;
const IMAGE_SCN_CNT_INITIALIZED_DATA = 0x00000040;
const IMAGE_SCN_MEM_READ = 0x40000000;
const IMAGE_SYM_CLASS_STATIC = 3;
const SUBDIR_FLAG = 0x80000000;

function align4(size) {
  return (size + 3) & ~3;
}

/**
 * Builds a minimal, deterministic COFF object (.syso) containing a single
 * .rsrc section with RT_MANIFEST (type 24, id 1, lang 1033).
 */
export function buildManifestSyso(
  arch,
  manifestXml = WINDOWS_LONG_PATH_MANIFEST_XML,
) {
  const spec = ARCH_SPEC[arch];
  if (!spec) {
    throw new Error(`Unsupported Windows Go architecture: ${arch}`);
  }
  const manifestBytes = Buffer.from(manifestXml, "utf8");
  if (manifestBytes.length === 0) {
    throw new Error("Windows manifest XML must not be empty");
  }

  // .rsrc layout:
  //   0..23:  Type directory (16B header + 8B entry -> id dir at 24)
  //   24..47: ID directory   (16B header + 8B entry -> lang dir at 48)
  //   48..71: Lang directory (16B header + 8B entry -> data entry at 72)
  //   72..87: IMAGE_RESOURCE_DATA_ENTRY (OffsetToData=88, Size, CodePage=0, Reserved=0)
  //   88..:   UTF-8 manifest XML, zero-padded to 4-byte alignment
  const dataEntryOffset = 72;
  const manifestOffset = 88;
  const rsrcSize = align4(manifestOffset + manifestBytes.length);
  const rsrc = Buffer.alloc(rsrcSize);

  // Type directory -> RT_MANIFEST (24)
  rsrc.writeUInt16LE(1, 14);
  rsrc.writeUInt32LE(RT_MANIFEST, 16);
  rsrc.writeUInt32LE((SUBDIR_FLAG | 24) >>> 0, 20);

  // ID directory -> CREATEPROCESS_MANIFEST_RESOURCE_ID (1)
  rsrc.writeUInt16LE(1, 24 + 14);
  rsrc.writeUInt32LE(CREATEPROCESS_MANIFEST_RESOURCE_ID, 24 + 16);
  rsrc.writeUInt32LE((SUBDIR_FLAG | 48) >>> 0, 24 + 20);

  // Language directory -> en-US (1033)
  rsrc.writeUInt16LE(1, 48 + 14);
  rsrc.writeUInt32LE(LANG_EN_US, 48 + 16);
  rsrc.writeUInt32LE(dataEntryOffset, 48 + 20);

  // IMAGE_RESOURCE_DATA_ENTRY: relocation at offset 72 turns manifestOffset
  // into (.rsrc virtual address + manifestOffset) at link time.
  rsrc.writeUInt32LE(manifestOffset, dataEntryOffset);
  rsrc.writeUInt32LE(manifestBytes.length, dataEntryOffset + 4);
  rsrc.writeUInt32LE(0, dataEntryOffset + 8);
  rsrc.writeUInt32LE(0, dataEntryOffset + 12);
  manifestBytes.copy(rsrc, manifestOffset);

  const fileHeaderSize = 20;
  const sectionHeaderSize = 40;
  const rawDataPointer = fileHeaderSize + sectionHeaderSize;
  const relocPointer = rawDataPointer + rsrcSize;
  const relocSize = 10;
  const symbolTablePointer = relocPointer + relocSize;
  const symbolTableSize = 18;
  const stringTableSize = 4;

  const out = Buffer.alloc(
    symbolTablePointer + symbolTableSize + stringTableSize,
  );

  // COFF File Header (20 bytes)
  out.writeUInt16LE(spec.machine, 0);
  out.writeUInt16LE(1, 2); // NumberOfSections
  out.writeUInt32LE(0, 4); // TimeDateStamp (deterministic)
  out.writeUInt32LE(symbolTablePointer, 8);
  out.writeUInt32LE(1, 12); // NumberOfSymbols
  out.writeUInt16LE(0, 16); // SizeOfOptionalHeader
  out.writeUInt16LE(0, 18); // Characteristics

  // Section Header ".rsrc" (40 bytes)
  out.write(".rsrc", fileHeaderSize, "ascii");
  out.writeUInt32LE(0, fileHeaderSize + 8); // VirtualSize
  out.writeUInt32LE(0, fileHeaderSize + 12); // VirtualAddress
  out.writeUInt32LE(rsrcSize, fileHeaderSize + 16); // SizeOfRawData
  out.writeUInt32LE(rawDataPointer, fileHeaderSize + 20); // PointerToRawData
  out.writeUInt32LE(relocPointer, fileHeaderSize + 24); // PointerToRelocations
  out.writeUInt32LE(0, fileHeaderSize + 28); // PointerToLineNumbers
  out.writeUInt16LE(1, fileHeaderSize + 32); // NumberOfRelocations
  out.writeUInt16LE(0, fileHeaderSize + 34); // NumberOfLineNumbers
  out.writeUInt32LE(
    (IMAGE_SCN_CNT_INITIALIZED_DATA | IMAGE_SCN_MEM_READ) >>> 0,
    fileHeaderSize + 36,
  );

  // Raw .rsrc section data
  rsrc.copy(out, rawDataPointer);

  // Relocation for IMAGE_RESOURCE_DATA_ENTRY.OffsetToData (10 bytes)
  out.writeUInt32LE(dataEntryOffset, relocPointer); // VirtualAddress
  out.writeUInt32LE(0, relocPointer + 4); // SymbolTableIndex (.rsrc)
  out.writeUInt16LE(spec.addr32nbReloc, relocPointer + 8); // Type

  // COFF Symbol Table entry for ".rsrc" section (18 bytes)
  out.write(".rsrc", symbolTablePointer, "ascii");
  out.writeUInt32LE(0, symbolTablePointer + 8); // Value
  out.writeInt16LE(1, symbolTablePointer + 12); // SectionNumber (1-based)
  out.writeUInt16LE(0, symbolTablePointer + 14); // Type
  out.writeUInt8(IMAGE_SYM_CLASS_STATIC, symbolTablePointer + 16);
  out.writeUInt8(0, symbolTablePointer + 17); // NumberOfAuxSymbols

  // Empty COFF String Table (4-byte length prefix = 4)
  out.writeUInt32LE(stringTableSize, symbolTablePointer + symbolTableSize);

  return out;
}

export async function syncManifestSysoFiles({
  root = repositoryRoot,
  check = false,
} = {}) {
  const byArch = Object.fromEntries(
    GO_WINDOWS_ARCHS.map((arch) => [arch, buildManifestSyso(arch)]),
  );
  const mismatched = [];
  const written = [];
  for (const dir of GO_WINDOWS_MANIFEST_TARGETS) {
    for (const arch of GO_WINDOWS_ARCHS) {
      const relativePath = `${dir}/rsrc_windows_${arch}.syso`;
      const fullPath = path.join(root, relativePath);
      const expected = byArch[arch];
      if (check) {
        const actual = await readFile(fullPath).catch(() => null);
        if (!actual || !actual.equals(expected)) {
          mismatched.push(relativePath);
        }
      } else {
        await writeFile(fullPath, expected);
        written.push(relativePath);
      }
    }
  }
  if (check && mismatched.length > 0) {
    throw new Error(
      `Out-of-date or missing Windows manifest .syso files (run \`node scripts/generate-win-manifest-syso.mjs\`): ${mismatched.join(", ")}`,
    );
  }
  return {
    written,
    count: GO_WINDOWS_MANIFEST_TARGETS.length * GO_WINDOWS_ARCHS.length,
  };
}

if (
  process.argv[1] &&
  import.meta.url === pathToFileURL(path.resolve(process.argv[1])).href
) {
  const args = process.argv.slice(2);
  const check = args.includes("--check");
  if (args.some((arg) => arg !== "--check")) {
    throw new Error(
      "Usage: node scripts/generate-win-manifest-syso.mjs [--check]",
    );
  }
  const result = await syncManifestSysoFiles({ check });
  process.stdout.write(
    check
      ? `Verified ${result.count} Windows manifest .syso files.\n`
      : `Generated ${result.written.length} Windows manifest .syso files.\n`,
  );
}
