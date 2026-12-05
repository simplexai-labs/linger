import { describe, expect, it } from "vitest";

import {
  buildManifestSyso,
  GO_WINDOWS_ARCHS,
  GO_WINDOWS_MANIFEST_TARGETS,
  syncManifestSysoFiles,
  WINDOWS_LONG_PATH_MANIFEST_XML,
} from "./generate-win-manifest-syso.mjs";

describe("generate-win-manifest-syso", () => {
  it("declares longPathAware=true, asInvoker, and Windows 10/11 compatibility without activeCodePage", () => {
    expect(WINDOWS_LONG_PATH_MANIFEST_XML).toContain(
      '<longPathAware xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">true</longPathAware>',
    );
    expect(WINDOWS_LONG_PATH_MANIFEST_XML).toContain(
      '<requestedExecutionLevel level="asInvoker" uiAccess="false"/>',
    );
    expect(WINDOWS_LONG_PATH_MANIFEST_XML).toContain(
      '<supportedOS Id="{8e0f7a12-bfb3-4fe8-b9a5-48fd50a15a9a}"/>',
    );
    expect(WINDOWS_LONG_PATH_MANIFEST_XML).not.toContain("activeCodePage");
  });

  it("emits deterministic COFF .rsrc objects for amd64 and arm64", () => {
    const amd64 = buildManifestSyso("amd64");
    const arm64 = buildManifestSyso("arm64");

    expect(amd64.equals(buildManifestSyso("amd64"))).toBe(true);
    expect(arm64.equals(buildManifestSyso("arm64"))).toBe(true);

    // COFF machine header & TimeDateStamp=0.
    expect(amd64.readUInt16LE(0)).toBe(0x8664);
    expect(amd64.readUInt32LE(4)).toBe(0);
    expect(arm64.readUInt16LE(0)).toBe(0xaa64);
    expect(arm64.readUInt32LE(4)).toBe(0);

    // Relocation type: AMD64_ADDR32NB (0x0003), ARM64_ADDR32NB (0x0002).
    const relocOffsetAmd64 = amd64.readUInt32LE(20 + 24);
    const relocOffsetArm64 = arm64.readUInt32LE(20 + 24);
    expect(amd64.readUInt16LE(relocOffsetAmd64 + 8)).toBe(0x0003);
    expect(arm64.readUInt16LE(relocOffsetArm64 + 8)).toBe(0x0002);
  });

  it("matches every checked-in Go Windows manifest .syso byte-for-byte", async () => {
    const result = await syncManifestSysoFiles({ check: true });
    expect(result.count).toBe(
      GO_WINDOWS_MANIFEST_TARGETS.length * GO_WINDOWS_ARCHS.length,
    );
  });
});
