import { describe, expect, it } from "vitest";

import {
  CREATEPROCESS_MANIFEST_RESOURCE_ID,
  enableLongPathAwareManifest,
  patchManifestEntries,
  RT_MANIFEST,
  type PeResourceEntry,
} from "../../packaging/win/resources.mjs";

// Real Electron 44 win32-x64 RT_MANIFEST structure.
const ELECTRON_MANIFEST = `<?xml version="1.0" encoding="UTF-8"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
<asmv3:application xmlns:asmv3="urn:schemas-microsoft-com:asm.v3"><asmv3:windowsSettings xmlns="http://schemas.microsoft.com/SMI/2005/WindowsSettings"><disableWindowFiltering xmlns="http://schemas.microsoft.com/SMI/2011/WindowsSettings">true</disableWindowFiltering></asmv3:windowsSettings><asmv3:windowsSettings xmlns="http://schemas.microsoft.com/SMI/2005/WindowsSettings"><dpiAware>true/pm</dpiAware></asmv3:windowsSettings></asmv3:application><trustInfo xmlns="urn:schemas-microsoft-com:asm.v3"><security><requestedPrivileges><requestedExecutionLevel level="asInvoker" uiAccess="false"/></requestedPrivileges></security></trustInfo><dependency><dependentAssembly><assemblyIdentity type="win32" name="Microsoft.Windows.Common-Controls" version="6.0.0.0" processorArchitecture="*" publicKeyToken="6595b64144ccf1df" language="*"/></dependentAssembly></dependency><compatibility xmlns="urn:schemas-microsoft-com:compatibility.v1"><application><supportedOS Id="{e2011457-1546-43c5-a5fe-008deee3d3f0}"/><supportedOS Id="{35138b9a-5d96-4fbd-8e2d-a2440225f93a}"/><supportedOS Id="{4a2f28e3-53b9-4441-ba9c-d69d4a4a6e38}"/><supportedOS Id="{1f676c76-80e1-4239-95bb-83d0f6d0da78}"/><supportedOS Id="{8e0f7a12-bfb3-4fe8-b9a5-48fd50a15a9a}"/><maxversiontested Id="10.0.18362.0"/></application></compatibility></assembly>
`;

function toArrayBuffer(text: string): ArrayBuffer {
  const bytes = Buffer.from(text, "utf8");
  return bytes.buffer.slice(
    bytes.byteOffset,
    bytes.byteOffset + bytes.byteLength,
  );
}

describe("enableLongPathAwareManifest", () => {
  it("injects longPathAware into Electron's manifest while preserving every existing section", () => {
    const patched = enableLongPathAwareManifest(ELECTRON_MANIFEST);

    expect(patched).toContain(
      '<asmv3:windowsSettings><longPathAware xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">true</longPathAware></asmv3:windowsSettings></asmv3:application>',
    );
    expect(patched).toContain(
      '<disableWindowFiltering xmlns="http://schemas.microsoft.com/SMI/2011/WindowsSettings">true</disableWindowFiltering>',
    );
    expect(patched).toContain("<dpiAware>true/pm</dpiAware>");
    expect(patched).toContain(
      '<requestedExecutionLevel level="asInvoker" uiAccess="false"/>',
    );
    expect(patched).toContain('name="Microsoft.Windows.Common-Controls"');
    expect(patched).toContain(
      '<supportedOS Id="{8e0f7a12-bfb3-4fe8-b9a5-48fd50a15a9a}"/>',
    );
    expect(patched).toContain('<maxversiontested Id="10.0.18362.0"/>');
    expect(patched).not.toContain("activeCodePage");
  });

  it("is idempotent when applied repeatedly", () => {
    const once = enableLongPathAwareManifest(ELECTRON_MANIFEST);
    const twice = enableLongPathAwareManifest(once);

    expect(twice).toBe(once);
    expect(twice.match(/longPathAware/g)).toHaveLength(2);
  });

  it("preserves manifests that already enable longPathAware with a namespace prefix", () => {
    const existing = `<?xml version="1.0" encoding="UTF-8"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
  <application xmlns="urn:schemas-microsoft-com:asm.v3">
    <windowsSettings xmlns:ws2="http://schemas.microsoft.com/SMI/2016/WindowsSettings">
      <ws2:longPathAware>true</ws2:longPathAware>
    </windowsSettings>
  </application>
</assembly>`;

    expect(enableLongPathAwareManifest(existing)).toBe(existing);
  });

  it("flips an existing false longPathAware declaration to true", () => {
    const disabled = `<?xml version="1.0" encoding="UTF-8"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
  <application xmlns="urn:schemas-microsoft-com:asm.v3">
    <windowsSettings>
      <longPathAware xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">false</longPathAware>
    </windowsSettings>
  </application>
</assembly>`;

    const patched = enableLongPathAwareManifest(disabled);
    expect(patched).toContain(
      '<longPathAware xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">true</longPathAware>',
    );
    expect(patched).not.toContain(">false<");
  });

  it("inserts into an unprefixed asm.v3 application without touching compatibility application", () => {
    const manifest = `<?xml version="1.0" encoding="UTF-8"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
  <compatibility xmlns="urn:schemas-microsoft-com:compatibility.v1">
    <application>
      <supportedOS Id="{8e0f7a12-bfb3-4fe8-b9a5-48fd50a15a9a}"/>
    </application>
  </compatibility>
  <application xmlns="urn:schemas-microsoft-com:asm.v3">
    <windowsSettings>
      <dpiAware xmlns="http://schemas.microsoft.com/SMI/2005/WindowsSettings">true</dpiAware>
    </windowsSettings>
  </application>
</assembly>`;

    const patched = enableLongPathAwareManifest(manifest);
    const compatEnd = patched.indexOf("</compatibility>");
    const longPathPos = patched.indexOf("longPathAware");
    expect(compatEnd).toBeGreaterThan(0);
    expect(longPathPos).toBeGreaterThan(compatEnd);
    expect(patched).toContain(
      '<windowsSettings><longPathAware xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">true</longPathAware></windowsSettings></application>',
    );
  });

  it("adds an asm.v3 application block before </assembly> when none exists", () => {
    const minimal = `<?xml version="1.0" encoding="UTF-8"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
  <compatibility xmlns="urn:schemas-microsoft-com:compatibility.v1">
    <application>
      <supportedOS Id="{8e0f7a12-bfb3-4fe8-b9a5-48fd50a15a9a}"/>
    </application>
  </compatibility>
</assembly>`;

    const patched = enableLongPathAwareManifest(minimal);
    expect(patched).toContain(
      '<application xmlns="urn:schemas-microsoft-com:asm.v3"><windowsSettings><longPathAware xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">true</longPathAware></windowsSettings></application></assembly>',
    );
    expect(patched).toContain(
      '<supportedOS Id="{8e0f7a12-bfb3-4fe8-b9a5-48fd50a15a9a}"/>',
    );
  });

  it("ignores commented-out longPathAware declarations", () => {
    const commented = `<?xml version="1.0" encoding="UTF-8"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
  <!-- <longPathAware>true</longPathAware> -->
</assembly>`;

    const patched = enableLongPathAwareManifest(commented);
    expect(patched).toContain(
      '<application xmlns="urn:schemas-microsoft-com:asm.v3"><windowsSettings><longPathAware xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">true</longPathAware></windowsSettings></application></assembly>',
    );
  });

  it("throws on malformed manifests missing </assembly>", () => {
    expect(() => enableLongPathAwareManifest("<assembly>")).toThrow(
      "missing </assembly>",
    );
  });
});

describe("patchManifestEntries", () => {
  it("updates RT_MANIFEST entry in-place while preserving metadata and unrelated entries", () => {
    const otherBin = toArrayBuffer("other-resource");
    const otherEntry: PeResourceEntry = {
      type: 16,
      id: 1,
      lang: 1033,
      codepage: 1200,
      bin: otherBin,
    };
    const manifestEntry: PeResourceEntry = {
      type: RT_MANIFEST,
      id: CREATEPROCESS_MANIFEST_RESOURCE_ID,
      lang: 1033,
      codepage: 0,
      bin: toArrayBuffer(ELECTRON_MANIFEST),
    };
    const entries: PeResourceEntry[] = [otherEntry, manifestEntry];

    expect(patchManifestEntries(entries)).toBe(1);
    expect(otherEntry.bin).toBe(otherBin);
    expect(manifestEntry.type).toBe(RT_MANIFEST);
    expect(manifestEntry.id).toBe(CREATEPROCESS_MANIFEST_RESOURCE_ID);
    expect(manifestEntry.lang).toBe(1033);
    expect(manifestEntry.codepage).toBe(0);
    expect(manifestEntry.bin).toBeInstanceOf(ArrayBuffer);

    const updated = Buffer.from(manifestEntry.bin).toString("utf8");
    expect(updated).toContain(
      '<longPathAware xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">true</longPathAware>',
    );
    expect(updated).toContain("<dpiAware>true/pm</dpiAware>");
  });

  it("throws when the executable contains no RT_MANIFEST resource", () => {
    const entries: PeResourceEntry[] = [
      {
        type: 16,
        id: 1,
        lang: 1033,
        codepage: 1200,
        bin: toArrayBuffer("version-info"),
      },
    ];
    expect(() => patchManifestEntries(entries)).toThrow(
      "no embedded RT_MANIFEST resource (ID 1)",
    );
  });

  it("fails closed when only a non-ID-1 RT_MANIFEST entry exists", () => {
    const dllManifestBin = toArrayBuffer(ELECTRON_MANIFEST);
    const entries: PeResourceEntry[] = [
      {
        type: RT_MANIFEST,
        id: 2,
        lang: 1033,
        codepage: 0,
        bin: dllManifestBin,
      },
    ];
    expect(() => patchManifestEntries(entries)).toThrow(
      "no embedded RT_MANIFEST resource (ID 1)",
    );
    expect(entries[0]?.bin).toBe(dllManifestBin);
  });
});
