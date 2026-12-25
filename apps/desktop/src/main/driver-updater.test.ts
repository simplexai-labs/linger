import {
  NVIDIA_DRIVER_DOWNLOAD_URL,
  NVIDIA_DRIVER_GUIDE_URL,
  type DesktopDriverInstallState,
} from "@linger/service-kit/nvidia-driver";
import { existsSync } from "node:fs";
import { mkdtemp, readdir, rm, writeFile } from "node:fs/promises";
import os from "node:os";
import path from "node:path";

import { afterEach, describe, expect, it, vi } from "vitest";

import {
  DriverUpdater,
  detectWindowsNvidiaApp,
  parseNvidiaDriverLookupResponse,
  type PendingDriverUpdateRecord,
  type WindowsDirectInstallDeps,
} from "./driver-updater.js";

const tempDirs: string[] = [];

async function makeTempDir(): Promise<string> {
  const dir = await mkdtemp(path.join(os.tmpdir(), "linger-driver-updater-"));
  tempDirs.push(dir);
  return dir;
}

function lookupJson(
  version = "621.24",
  downloadUrl = "https://us.download.nvidia.com/Windows/621.24/621.24-desktop-win10-win11-64bit-international-dch-whql.exe",
) {
  return {
    Success: "1",
    IDS: [
      {
        downloadInfo: {
          Version: version,
          IsWHQL: "1",
          IsDC: "1",
          DownloadURL: downloadUrl,
        },
      },
    ],
  };
}

function bytesResponse(body: string, status = 200): Response {
  const buf = Buffer.from(body);
  return new Response(buf, {
    status,
    headers: { "content-length": String(buf.length) },
  });
}

afterEach(async () => {
  while (tempDirs.length > 0) {
    const dir = tempDirs.pop()!;
    await rm(dir, { recursive: true, force: true });
  }
});

describe("detectWindowsNvidiaApp", () => {
  it("prefers NVIDIA App over legacy GeForce Experience when both exist", () => {
    const present = new Set([
      "C:\\Program Files\\NVIDIA Corporation\\NVIDIA app\\NVIDIA.App.exe",
      "C:\\Program Files\\NVIDIA Corporation\\NVIDIA GeForce Experience\\NVIDIA GeForce Experience.exe",
    ]);
    const detected = detectWindowsNvidiaApp((file) => present.has(file), {
      ProgramFiles: "C:\\Program Files",
    });
    expect(detected).toEqual({
      kind: "nvidia_app",
      executable:
        "C:\\Program Files\\NVIDIA Corporation\\NVIDIA app\\NVIDIA.App.exe",
    });
  });

  it("falls back to legacy GeForce Experience when NVIDIA App is absent", () => {
    const present = new Set([
      "D:\\Apps\\NVIDIA Corporation\\NVIDIA GeForce Experience\\NVIDIA GeForce Experience.exe",
    ]);
    const detected = detectWindowsNvidiaApp((file) => present.has(file), {
      ProgramFiles: "D:\\Apps",
    });
    expect(detected).toEqual({
      kind: "geforce_experience",
      executable:
        "D:\\Apps\\NVIDIA Corporation\\NVIDIA GeForce Experience\\NVIDIA GeForce Experience.exe",
    });
  });

  it("returns none when neither app is installed", () => {
    expect(detectWindowsNvidiaApp(() => false, {})).toEqual({ kind: "none" });
  });
});

describe("parseNvidiaDriverLookupResponse", () => {
  it("accepts WHQL DCH entries hosted on NVIDIA CDN and rejects untrusted hosts", () => {
    expect(parseNvidiaDriverLookupResponse(lookupJson())).toEqual({
      version: "621.24",
      downloadUrl:
        "https://us.download.nvidia.com/Windows/621.24/621.24-desktop-win10-win11-64bit-international-dch-whql.exe",
    });
    expect(
      parseNvidiaDriverLookupResponse(
        lookupJson("621.24", "https://evil.example.com/driver.exe"),
      ),
    ).toBeUndefined();
  });
});

describe("DriverUpdater", () => {
  it("launches NVIDIA App on Windows and opens verified official URLs", async () => {
    const launched: string[] = [];
    const opened: string[] = [];
    const exe =
      "C:\\Program Files\\NVIDIA Corporation\\NVIDIA app\\NVIDIA.App.exe";
    const updater = new DriverUpdater({
      platform: "win32",
      existsSync: (file) => file === exe,
      env: { ProgramFiles: "C:\\Program Files" },
      launchExecutable: async (file) => {
        launched.push(file);
      },
      openExternal: async (url) => {
        opened.push(url);
      },
    });

    expect(updater.capabilities()).toEqual({
      platform: "win32",
      nvidiaApp: "nvidia_app",
      directInstallSupported: false,
    });
    expect(await updater.openNvidiaApp()).toEqual({ ok: true });
    expect(launched).toEqual([exe]);

    expect(await updater.openOfficialDownload()).toEqual({ ok: true });
    expect(await updater.openGuide()).toEqual({ ok: true });
    expect(opened).toEqual([
      NVIDIA_DRIVER_DOWNLOAD_URL,
      NVIDIA_DRIVER_GUIDE_URL,
    ]);
  });

  it("reports unsupported on non-Windows platforms", async () => {
    const updater = new DriverUpdater({
      platform: "linux",
      existsSync: () => true,
      env: {},
      launchExecutable: vi.fn(),
      openExternal: vi.fn(),
    });

    expect(updater.capabilities()).toEqual({
      platform: "linux",
      nvidiaApp: "none",
      directInstallSupported: false,
    });
    expect(await updater.openNvidiaApp()).toEqual({
      ok: false,
      reason: "unsupported",
    });
    expect(
      await updater.startInstall({
        gpuName: "NVIDIA GeForce RTX 5060",
        requiredCuda: "13.0",
      }),
    ).toEqual({ ok: false, reason: "unsupported" });
  });

  it("runs verified download, Authenticode check, and silent install to completion and cleans up the installer", async () => {
    const downloadDirectory = await makeTempDir();
    const states: DesktopDriverInstallState[] = [];
    const busyEvents: boolean[] = [];
    let pending: PendingDriverUpdateRecord | undefined;
    let verifiedPath = "";
    let installedPath = "";

    const fetchMock = vi.fn(async (input: string | URL | Request) => {
      const url = String(input);
      if (url.includes("AjaxDriverService.php")) {
        expect(url).toContain("psid=131");
        expect(url).toContain("pfid=1078");
        return new Response(JSON.stringify(lookupJson("621.24")), {
          status: 200,
          headers: { "content-type": "application/json" },
        });
      }
      return bytesResponse("signed-nvidia-installer-bytes");
    });

    const updater = new DriverUpdater({
      platform: "win32",
      arch: "x64",
      existsSync: () => false,
      env: {},
      launchExecutable: vi.fn(),
      openExternal: vi.fn(),
      onStateChange: (state) => states.push(state),
      onBusyChange: (busy) => busyEvents.push(busy),
      directInstall: {
        downloadDirectory,
        fetch: fetchMock as typeof fetch,
        detectGpuName: vi.fn(async () => "NVIDIA GeForce RTX 5060"),
        verifyAuthenticode: vi.fn(async (exePath) => {
          verifiedPath = exePath;
          expect(existsSync(exePath)).toBe(true);
          return { valid: true, subject: "CN=NVIDIA Corporation" };
        }),
        runInstaller: vi.fn(async (exePath: string) => {
          installedPath = exePath;
          return { outcome: "completed" as const };
        }),
        readPendingUpdate: () => pending,
        writePendingUpdate: (record) => {
          pending = record;
        },
      },
    });

    expect(updater.capabilities().directInstallSupported).toBe(true);
    expect(
      await updater.startInstall({
        gpuName: "NVIDIA GeForce RTX 5060",
        requiredCuda: "13.0",
        resumeModelId: "inkling-2-mini-q3-poly:UD-Q3_K_XL",
      }),
    ).toEqual({ ok: true });

    await updater.waitForIdle();

    expect(verifiedPath).toBe(installedPath);
    expect(existsSync(verifiedPath)).toBe(false);
    expect(await readdir(downloadDirectory)).toEqual([]);
    expect(pending).toBeUndefined();
    expect(updater.installState()).toEqual({
      phase: "completed",
      version: "621.24",
      resumeModelId: "inkling-2-mini-q3-poly:UD-Q3_K_XL",
    });
    expect(states.map((s) => s.phase)).toEqual([
      "downloading",
      "downloading",
      "verifying",
      "installing",
      "completed",
    ]);
    expect(busyEvents.at(0)).toBe(true);
    expect(busyEvents.at(-1)).toBe(false);
  });

  it("persists pendingDriverUpdate on reboot_required and transitions to completed after reboot", async () => {
    const downloadDirectory = await makeTempDir();
    let pending: PendingDriverUpdateRecord | undefined;
    const installTimeMs = Date.parse("2026-11-24T12:00:00.000Z");

    const fetchMock = vi.fn(async (input: string | URL | Request) => {
      const url = String(input);
      if (url.includes("AjaxDriverService.php")) {
        expect(url).toContain("psid=133");
        expect(url).toContain("pfid=1079");
        return new Response(
          JSON.stringify(
            lookupJson(
              "621.24",
              "https://us.download.nvidia.com/Windows/621.24/621.24-notebook-win10-win11-64bit-international-dch-whql.exe",
            ),
          ),
          { status: 200 },
        );
      }
      return bytesResponse("notebook-driver-payload");
    });

    const baseDirect: WindowsDirectInstallDeps = {
      downloadDirectory,
      fetch: fetchMock as typeof fetch,
      detectGpuName: vi.fn(async () => undefined),
      verifyAuthenticode: vi.fn(async () => ({
        valid: true,
        subject: "CN=NVIDIA Corporation",
      })),
      runInstaller: vi.fn(async () => ({
        outcome: "reboot_required" as const,
      })),
      readPendingUpdate: () => pending,
      writePendingUpdate: (record) => {
        pending = record;
      },
      now: () => installTimeMs,
      systemUptimeSeconds: () => 3600,
    };

    const updater = new DriverUpdater({
      platform: "win32",
      arch: "x64",
      existsSync: () => false,
      env: {},
      launchExecutable: vi.fn(),
      openExternal: vi.fn(),
      directInstall: baseDirect,
    });

    expect(
      await updater.startInstall({
        gpuName: "NVIDIA GeForce RTX 5060 Laptop GPU",
        requiredCuda: "13.0",
        resumeModelId: "inkling-2-mini-q3-poly:UD-Q3_K_XL",
      }),
    ).toEqual({ ok: true });
    await updater.waitForIdle();

    expect(updater.installState()).toEqual({
      phase: "reboot_required",
      version: "621.24",
      resumeModelId: "inkling-2-mini-q3-poly:UD-Q3_K_XL",
    });
    expect(pending).toEqual({
      targetVersion: "621.24",
      resumeModelId: "inkling-2-mini-q3-poly:UD-Q3_K_XL",
      updatedAt: "2026-11-24T12:00:00.000Z",
    });

    // App restart BEFORE Windows reboots still shows reboot_required.
    const beforeReboot = new DriverUpdater({
      platform: "win32",
      arch: "x64",
      existsSync: () => false,
      env: {},
      launchExecutable: vi.fn(),
      openExternal: vi.fn(),
      directInstall: {
        ...baseDirect,
        now: () => installTimeMs + 5 * 60_000,
        systemUptimeSeconds: () => 3900,
      },
    });
    expect(beforeReboot.installState()).toEqual({
      phase: "reboot_required",
      version: "621.24",
      resumeModelId: "inkling-2-mini-q3-poly:UD-Q3_K_XL",
    });

    // App launch AFTER Windows reboots (uptime 60s < 5 min since install) marks completed.
    const afterReboot = new DriverUpdater({
      platform: "win32",
      arch: "x64",
      existsSync: () => false,
      env: {},
      launchExecutable: vi.fn(),
      openExternal: vi.fn(),
      directInstall: {
        ...baseDirect,
        now: () => installTimeMs + 5 * 60_000,
        systemUptimeSeconds: () => 60,
      },
    });
    expect(afterReboot.installState()).toEqual({
      phase: "completed",
      version: "621.24",
      resumeModelId: "inkling-2-mini-q3-poly:UD-Q3_K_XL",
    });

    afterReboot.clearInstallState();
    expect(afterReboot.installState()).toEqual({ phase: "idle" });
    expect(pending).toBeUndefined();
  });

  it("deletes the downloaded binary and refuses execution when Authenticode signature fails", async () => {
    const downloadDirectory = await makeTempDir();
    const runInstaller = vi.fn();
    const fetchMock = vi.fn(async (input: string | URL | Request) => {
      if (String(input).includes("AjaxDriverService.php")) {
        return new Response(JSON.stringify(lookupJson("621.24")), {
          status: 200,
        });
      }
      return bytesResponse("tampered-binary");
    });

    const updater = new DriverUpdater({
      platform: "win32",
      arch: "x64",
      existsSync: () => false,
      env: {},
      launchExecutable: vi.fn(),
      openExternal: vi.fn(),
      directInstall: {
        downloadDirectory,
        fetch: fetchMock as typeof fetch,
        detectGpuName: vi.fn(async () => "NVIDIA GeForce RTX 5060"),
        verifyAuthenticode: vi.fn(async () => ({
          valid: false,
          subject: "CN=Untrusted",
        })),
        runInstaller,
        readPendingUpdate: () => undefined,
        writePendingUpdate: vi.fn(),
      },
    });

    expect(
      await updater.startInstall({
        gpuName: "NVIDIA GeForce RTX 5060",
        requiredCuda: "13.0",
      }),
    ).toEqual({ ok: true });
    await updater.waitForIdle();

    expect(runInstaller).not.toHaveBeenCalled();
    expect(await readdir(downloadDirectory)).toEqual([]);
    expect(updater.installState()).toEqual({
      phase: "failed",
      code: "SIGNATURE_INVALID",
    });
  });

  it("rejects redirects off NVIDIA CDN, versions below requiredDriver, non-RTX GPUs, and UAC cancellation", async () => {
    const downloadDirectory = await makeTempDir();

    // 1. Redirect off NVIDIA CDN fails cleanly without executing anything.
    const redirectFetch = vi.fn(async (input: string | URL | Request) => {
      if (String(input).includes("AjaxDriverService.php")) {
        return new Response(JSON.stringify(lookupJson("621.24")), {
          status: 200,
        });
      }
      return new Response(null, {
        status: 302,
        headers: { location: "https://mirror.untrusted.example/driver.exe" },
      });
    });
    const redirectUpdater = new DriverUpdater({
      platform: "win32",
      arch: "x64",
      existsSync: () => false,
      env: {},
      launchExecutable: vi.fn(),
      openExternal: vi.fn(),
      directInstall: {
        downloadDirectory,
        fetch: redirectFetch as typeof fetch,
        detectGpuName: vi.fn(async () => "NVIDIA GeForce RTX 5060"),
        verifyAuthenticode: vi.fn(),
        runInstaller: vi.fn(),
        readPendingUpdate: () => undefined,
        writePendingUpdate: vi.fn(),
      },
    });
    await redirectUpdater.startInstall({
      gpuName: "NVIDIA GeForce RTX 5060",
      requiredCuda: "13.0",
    });
    await redirectUpdater.waitForIdle();
    expect(redirectUpdater.installState()).toEqual({
      phase: "failed",
      code: "DOWNLOAD_FAILED",
    });

    // 2. Driver older than requiredDriver is rejected before downloading.
    const oldFetch = vi.fn(
      async () =>
        new Response(JSON.stringify(lookupJson("572.83")), { status: 200 }),
    );
    const oldUpdater = new DriverUpdater({
      platform: "win32",
      arch: "x64",
      existsSync: () => false,
      env: {},
      launchExecutable: vi.fn(),
      openExternal: vi.fn(),
      directInstall: {
        downloadDirectory,
        fetch: oldFetch as typeof fetch,
        detectGpuName: vi.fn(async () => "NVIDIA GeForce RTX 5060"),
        verifyAuthenticode: vi.fn(),
        runInstaller: vi.fn(),
        readPendingUpdate: () => undefined,
        writePendingUpdate: vi.fn(),
      },
    });
    await oldUpdater.startInstall({
      gpuName: "NVIDIA GeForce RTX 5060",
      requiredCuda: "13.0",
    });
    await oldUpdater.waitForIdle();
    expect(oldUpdater.installState()).toEqual({
      phase: "failed",
      code: "VERSION_TOO_OLD",
    });

    // 3. Enterprise Quadro / RTX Ada returns unsupported cleanly.
    expect(
      await oldUpdater.startInstall({
        gpuName: "NVIDIA RTX 6000 Ada Generation",
        requiredCuda: "13.0",
      }),
    ).toEqual({ ok: false, reason: "unsupported" });
    expect(oldUpdater.installState()).toEqual({
      phase: "failed",
      code: "UNSUPPORTED_GPU",
    });

    // 4. UAC cancellation maps to UAC_CANCELLED.
    const uacFetch = vi.fn(async (input: string | URL | Request) => {
      if (String(input).includes("AjaxDriverService.php")) {
        return new Response(JSON.stringify(lookupJson("621.24")), {
          status: 200,
        });
      }
      return bytesResponse("valid-installer");
    });
    const uacUpdater = new DriverUpdater({
      platform: "win32",
      arch: "x64",
      existsSync: () => false,
      env: {},
      launchExecutable: vi.fn(),
      openExternal: vi.fn(),
      directInstall: {
        downloadDirectory,
        fetch: uacFetch as typeof fetch,
        detectGpuName: vi.fn(async () => "NVIDIA GeForce RTX 5060"),
        verifyAuthenticode: vi.fn(async () => ({
          valid: true,
          subject: "CN=NVIDIA Corporation",
        })),
        runInstaller: vi.fn(async () => ({
          outcome: "uac_cancelled" as const,
        })),
        readPendingUpdate: () => undefined,
        writePendingUpdate: vi.fn(),
      },
    });
    await uacUpdater.startInstall({
      gpuName: "NVIDIA GeForce RTX 5060",
      requiredCuda: "13.0",
    });
    await uacUpdater.waitForIdle();
    expect(uacUpdater.installState()).toEqual({
      phase: "failed",
      code: "UAC_CANCELLED",
    });
  });

  it("transitions cleanly to DOWNLOAD_FAILED without unhandled rejection when downloadDirectory cannot be created", async () => {
    const tempDir = await makeTempDir();
    const blockingFile = path.join(tempDir, "not-a-directory");
    await writeFile(blockingFile, "occupied");
    const busyEvents: boolean[] = [];

    const fetchMock = vi.fn(async (input: string | URL | Request) => {
      if (String(input).includes("AjaxDriverService.php")) {
        return new Response(JSON.stringify(lookupJson("621.24")), {
          status: 200,
        });
      }
      return bytesResponse("installer-bytes");
    });

    const updater = new DriverUpdater({
      platform: "win32",
      arch: "x64",
      existsSync: () => false,
      env: {},
      launchExecutable: vi.fn(),
      openExternal: vi.fn(),
      onBusyChange: (busy) => busyEvents.push(busy),
      directInstall: {
        downloadDirectory: path.join(blockingFile, "nested"),
        fetch: fetchMock as typeof fetch,
        detectGpuName: vi.fn(async () => "NVIDIA GeForce RTX 5060"),
        verifyAuthenticode: vi.fn(),
        runInstaller: vi.fn(),
        readPendingUpdate: () => undefined,
        writePendingUpdate: vi.fn(),
      },
    });

    expect(
      await updater.startInstall({
        gpuName: "NVIDIA GeForce RTX 5060",
        requiredCuda: "13.0",
      }),
    ).toEqual({ ok: true });
    await expect(updater.waitForIdle()).resolves.toBeUndefined();
    expect(updater.installState()).toEqual({
      phase: "failed",
      code: "DOWNLOAD_FAILED",
    });
    expect(busyEvents.at(-1)).toBe(false);
  });

  it("returns busy for concurrent startInstall calls while GPU detection is in flight", async () => {
    const downloadDirectory = await makeTempDir();
    let resolveGpu!: (value: string | undefined) => void;
    const detectGpuName = vi.fn(
      () =>
        new Promise<string | undefined>((resolve) => {
          resolveGpu = resolve;
        }),
    );
    const runInstaller = vi.fn(async () => ({ outcome: "completed" as const }));
    const fetchMock = vi.fn(async (input: string | URL | Request) => {
      if (String(input).includes("AjaxDriverService.php")) {
        return new Response(JSON.stringify(lookupJson("621.24")), {
          status: 200,
        });
      }
      return bytesResponse("installer-bytes");
    });

    const updater = new DriverUpdater({
      platform: "win32",
      arch: "x64",
      existsSync: () => false,
      env: {},
      launchExecutable: vi.fn(),
      openExternal: vi.fn(),
      directInstall: {
        downloadDirectory,
        fetch: fetchMock as typeof fetch,
        detectGpuName,
        verifyAuthenticode: vi.fn(async () => ({
          valid: true,
          subject: "CN=NVIDIA Corporation",
        })),
        runInstaller,
        readPendingUpdate: () => undefined,
        writePendingUpdate: vi.fn(),
      },
    });

    const first = updater.startInstall({ requiredCuda: "13.0" });
    const second = await updater.startInstall({ requiredCuda: "13.0" });
    expect(second).toEqual({ ok: false, reason: "busy" });

    resolveGpu("NVIDIA GeForce RTX 5060");
    expect(await first).toEqual({ ok: true });
    await updater.waitForIdle();
    expect(detectGpuName).toHaveBeenCalledOnce();
    expect(runInstaller).toHaveBeenCalledOnce();
  });

  it("aborts stalled response headers on header timeout, cleans up, and allows retry", async () => {
    const downloadDirectory = await makeTempDir();
    const states: DesktopDriverInstallState[] = [];
    const busyEvents: boolean[] = [];
    let downloadAttempt = 0;
    let firstHeaderSignal: AbortSignal | undefined;
    const runInstaller = vi.fn(async () => ({ outcome: "completed" as const }));

    const fetchMock = vi.fn(
      async (input: string | URL | Request, init?: RequestInit) => {
        const url = String(input);
        if (url.includes("AjaxDriverService.php")) {
          return new Response(JSON.stringify(lookupJson("621.24")), {
            status: 200,
          });
        }
        downloadAttempt += 1;
        if (downloadAttempt === 1) {
          // Hop 0 redirects within NVIDIA CDN; hop 1 stalls on headers.
          return new Response(null, {
            status: 302,
            headers: {
              location:
                "https://download.nvidia.com/Windows/621.24/621.24-desktop-win10-win11-64bit-international-dch-whql.exe",
            },
          });
        }
        if (downloadAttempt === 2) {
          firstHeaderSignal = init?.signal ?? undefined;
          return await new Promise<Response>((_resolve, reject) => {
            init?.signal?.addEventListener(
              "abort",
              () => reject(init.signal?.reason ?? new Error("aborted")),
              { once: true },
            );
          });
        }
        return bytesResponse("retry-installer-bytes");
      },
    );

    const updater = new DriverUpdater({
      platform: "win32",
      arch: "x64",
      existsSync: () => false,
      env: {},
      launchExecutable: vi.fn(),
      openExternal: vi.fn(),
      onStateChange: (state) => states.push(state),
      onBusyChange: (busy) => busyEvents.push(busy),
      directInstall: {
        downloadDirectory,
        fetch: fetchMock as typeof fetch,
        downloadHeaderTimeoutMs: 25,
        downloadIdleTimeoutMs: 5_000,
        detectGpuName: vi.fn(async () => "NVIDIA GeForce RTX 5060"),
        verifyAuthenticode: vi.fn(async () => ({
          valid: true,
          subject: "CN=NVIDIA Corporation",
        })),
        runInstaller,
        readPendingUpdate: () => undefined,
        writePendingUpdate: vi.fn(),
      },
    });

    expect(
      await updater.startInstall({
        gpuName: "NVIDIA GeForce RTX 5060",
        requiredCuda: "13.0",
      }),
    ).toEqual({ ok: true });
    await updater.waitForIdle();

    expect(firstHeaderSignal?.aborted).toBe(true);
    expect(states.some((s) => s.phase === "downloading")).toBe(true);
    expect(updater.installState()).toEqual({
      phase: "failed",
      code: "DOWNLOAD_FAILED",
    });
    expect(busyEvents.at(-1)).toBe(false);
    expect(await readdir(downloadDirectory)).toEqual([]);

    // Retry succeeds without being trapped in busy or downloading.
    expect(
      await updater.startInstall({
        gpuName: "NVIDIA GeForce RTX 5060",
        requiredCuda: "13.0",
      }),
    ).toEqual({ ok: true });
    await updater.waitForIdle();
    expect(updater.installState()).toEqual({
      phase: "completed",
      version: "621.24",
    });
    expect(runInstaller).toHaveBeenCalledOnce();
  });

  it("aborts a stalled response body stream on idle timeout, cleans up partial files, and unblocks clear/retry", async () => {
    const downloadDirectory = await makeTempDir();
    const busyEvents: boolean[] = [];
    let streamCancelled = false;
    let downloadAttempt = 0;

    const fetchMock = vi.fn(async (input: string | URL | Request) => {
      const url = String(input);
      if (url.includes("AjaxDriverService.php")) {
        return new Response(JSON.stringify(lookupJson("621.24")), {
          status: 200,
        });
      }
      downloadAttempt += 1;
      if (downloadAttempt === 1) {
        const stalledBody = new ReadableStream<Uint8Array>({
          start(controller) {
            controller.enqueue(Buffer.from("partial-driver-chunk"));
          },
          cancel() {
            streamCancelled = true;
          },
        });
        return new Response(stalledBody, {
          status: 200,
          headers: { "content-length": "4096" },
        });
      }
      return bytesResponse("complete-driver-payload");
    });

    const updater = new DriverUpdater({
      platform: "win32",
      arch: "x64",
      existsSync: () => false,
      env: {},
      launchExecutable: vi.fn(),
      openExternal: vi.fn(),
      onBusyChange: (busy) => busyEvents.push(busy),
      directInstall: {
        downloadDirectory,
        fetch: fetchMock as typeof fetch,
        downloadHeaderTimeoutMs: 5_000,
        downloadIdleTimeoutMs: 30,
        detectGpuName: vi.fn(async () => "NVIDIA GeForce RTX 5060"),
        verifyAuthenticode: vi.fn(async () => ({
          valid: true,
          subject: "CN=NVIDIA Corporation",
        })),
        runInstaller: vi.fn(async () => ({ outcome: "completed" as const })),
        readPendingUpdate: () => undefined,
        writePendingUpdate: vi.fn(),
      },
    });

    expect(
      await updater.startInstall({
        gpuName: "NVIDIA GeForce RTX 5060",
        requiredCuda: "13.0",
      }),
    ).toEqual({ ok: true });
    await updater.waitForIdle();

    expect(streamCancelled).toBe(true);
    expect(updater.installState()).toEqual({
      phase: "failed",
      code: "DOWNLOAD_FAILED",
    });
    expect(busyEvents.at(-1)).toBe(false);
    expect(await readdir(downloadDirectory)).toEqual([]);

    updater.clearInstallState();
    expect(updater.installState()).toEqual({ phase: "idle" });

    expect(
      await updater.startInstall({
        gpuName: "NVIDIA GeForce RTX 5060",
        requiredCuda: "13.0",
      }),
    ).toEqual({ ok: true });
    await updater.waitForIdle();
    expect(updater.installState()).toEqual({
      phase: "completed",
      version: "621.24",
    });
  });

  it("resets the idle timer on each chunk and clears the header timer after headers arrive", async () => {
    const downloadDirectory = await makeTempDir();
    const chunks = ["chunk-1-", "chunk-2-", "chunk-3-", "chunk-4"];
    const totalBytes = Buffer.byteLength(chunks.join(""));

    const fetchMock = vi.fn(async (input: string | URL | Request) => {
      if (String(input).includes("AjaxDriverService.php")) {
        return new Response(JSON.stringify(lookupJson("621.24")), {
          status: 200,
        });
      }
      const steadyBody = new ReadableStream<Uint8Array>({
        async start(controller) {
          for (const chunk of chunks) {
            await new Promise((resolve) => setTimeout(resolve, 15));
            controller.enqueue(Buffer.from(chunk));
          }
          controller.close();
        },
      });
      return new Response(steadyBody, {
        status: 200,
        headers: { "content-length": String(totalBytes) },
      });
    });

    const updater = new DriverUpdater({
      platform: "win32",
      arch: "x64",
      existsSync: () => false,
      env: {},
      launchExecutable: vi.fn(),
      openExternal: vi.fn(),
      directInstall: {
        downloadDirectory,
        fetch: fetchMock as typeof fetch,
        downloadHeaderTimeoutMs: 25,
        downloadIdleTimeoutMs: 45,
        detectGpuName: vi.fn(async () => "NVIDIA GeForce RTX 5060"),
        verifyAuthenticode: vi.fn(async () => ({
          valid: true,
          subject: "CN=NVIDIA Corporation",
        })),
        runInstaller: vi.fn(async () => ({ outcome: "completed" as const })),
        readPendingUpdate: () => undefined,
        writePendingUpdate: vi.fn(),
      },
    });

    expect(
      await updater.startInstall({
        gpuName: "NVIDIA GeForce RTX 5060",
        requiredCuda: "13.0",
      }),
    ).toEqual({ ok: true });
    await updater.waitForIdle();
    expect(updater.installState()).toEqual({
      phase: "completed",
      version: "621.24",
    });
  });

  it("aborts an in-flight download on stop(), cleans up temp files, settles activeRun, and leaks no timers", async () => {
    const downloadDirectory = await makeTempDir();
    const busyEvents: boolean[] = [];
    let streamCancelled = false;
    let notifyStalledMidBody!: () => void;
    const stalledMidBody = new Promise<void>((resolve) => {
      notifyStalledMidBody = resolve;
    });
    const activeTimers = new Set<ReturnType<typeof setTimeout>>();
    const realSetTimeout = globalThis.setTimeout;
    const realClearTimeout = globalThis.clearTimeout;
    const setTimeoutSpy = vi
      .spyOn(globalThis, "setTimeout")
      .mockImplementation(((
        handler: TimerHandler,
        timeout?: number,
        ...args: unknown[]
      ) => {
        const id = realSetTimeout(
          (...cbArgs: unknown[]) => {
            activeTimers.delete(id);
            if (typeof handler === "function") {
              handler(...cbArgs);
            }
          },
          timeout,
          ...args,
        );
        activeTimers.add(id);
        return id;
      }) as unknown as typeof setTimeout);
    const clearTimeoutSpy = vi
      .spyOn(globalThis, "clearTimeout")
      .mockImplementation(((id?: ReturnType<typeof setTimeout>) => {
        if (id !== undefined) activeTimers.delete(id);
        realClearTimeout(id);
      }) as typeof clearTimeout);

    try {
      let pulls = 0;
      const fetchMock = vi.fn(async (input: string | URL | Request) => {
        if (String(input).includes("AjaxDriverService.php")) {
          return new Response(JSON.stringify(lookupJson("621.24")), {
            status: 200,
          });
        }
        const stalledBody = new ReadableStream<Uint8Array>({
          pull(controller) {
            pulls += 1;
            if (pulls === 1) {
              controller.enqueue(Buffer.from("partial-bytes-before-stop"));
              return;
            }
            notifyStalledMidBody();
            return new Promise<void>(() => {});
          },
          cancel() {
            streamCancelled = true;
          },
        });
        return new Response(stalledBody, {
          status: 200,
          headers: { "content-length": "8192" },
        });
      });

      const updater = new DriverUpdater({
        platform: "win32",
        arch: "x64",
        existsSync: () => false,
        env: {},
        launchExecutable: vi.fn(),
        openExternal: vi.fn(),
        onBusyChange: (busy) => busyEvents.push(busy),
        directInstall: {
          downloadDirectory,
          fetch: fetchMock as typeof fetch,
          downloadHeaderTimeoutMs: 60_000,
          downloadIdleTimeoutMs: 60_000,
          detectGpuName: vi.fn(async () => "NVIDIA GeForce RTX 5060"),
          verifyAuthenticode: vi.fn(),
          runInstaller: vi.fn(),
          readPendingUpdate: () => undefined,
          writePendingUpdate: vi.fn(),
        },
      });

      expect(
        await updater.startInstall({
          gpuName: "NVIDIA GeForce RTX 5060",
          requiredCuda: "13.0",
        }),
      ).toEqual({ ok: true });
      await stalledMidBody;
      expect(updater.installState().phase).toBe("downloading");
      expect(activeTimers.size).toBe(1);

      await updater.stop();

      expect(streamCancelled).toBe(true);
      expect(updater.installState()).toEqual({ phase: "idle" });
      expect(busyEvents.at(-1)).toBe(false);
      expect(await readdir(downloadDirectory)).toEqual([]);
      expect(activeTimers.size).toBe(0);
      await expect(updater.waitForIdle()).resolves.toBeUndefined();
    } finally {
      setTimeoutSpy.mockRestore();
      clearTimeoutSpy.mockRestore();
    }
  });

  it("aborts stalled response headers immediately on stop() without waiting for header timeout", async () => {
    const downloadDirectory = await makeTempDir();
    let headerSignal: AbortSignal | undefined;
    let notifyHeaderRequest!: () => void;
    const headerRequestStarted = new Promise<void>((resolve) => {
      notifyHeaderRequest = resolve;
    });

    const fetchMock = vi.fn(
      async (input: string | URL | Request, init?: RequestInit) => {
        if (String(input).includes("AjaxDriverService.php")) {
          return new Response(JSON.stringify(lookupJson("621.24")), {
            status: 200,
          });
        }
        headerSignal = init?.signal ?? undefined;
        notifyHeaderRequest();
        return await new Promise<Response>((_resolve, reject) => {
          init?.signal?.addEventListener(
            "abort",
            () => reject(init.signal?.reason ?? new Error("aborted")),
            { once: true },
          );
        });
      },
    );

    const updater = new DriverUpdater({
      platform: "win32",
      arch: "x64",
      existsSync: () => false,
      env: {},
      launchExecutable: vi.fn(),
      openExternal: vi.fn(),
      directInstall: {
        downloadDirectory,
        fetch: fetchMock as typeof fetch,
        downloadHeaderTimeoutMs: 60_000,
        downloadIdleTimeoutMs: 60_000,
        detectGpuName: vi.fn(async () => "NVIDIA GeForce RTX 5060"),
        verifyAuthenticode: vi.fn(),
        runInstaller: vi.fn(),
        readPendingUpdate: () => undefined,
        writePendingUpdate: vi.fn(),
      },
    });

    expect(
      await updater.startInstall({
        gpuName: "NVIDIA GeForce RTX 5060",
        requiredCuda: "13.0",
      }),
    ).toEqual({ ok: true });
    await headerRequestStarted;
    expect(updater.installState().phase).toBe("downloading");
    expect(headerSignal?.aborted).toBe(false);

    await updater.stop();

    expect(headerSignal?.aborted).toBe(true);
    expect(updater.installState()).toEqual({ phase: "idle" });
    expect(await readdir(downloadDirectory)).toEqual([]);
  });

  it("cancels an in-flight GPU detection cleanly when stop() runs before download starts", async () => {
    const downloadDirectory = await makeTempDir();
    let resolveGpu!: (value: string | undefined) => void;
    const fetchMock = vi.fn();

    const updater = new DriverUpdater({
      platform: "win32",
      arch: "x64",
      existsSync: () => false,
      env: {},
      launchExecutable: vi.fn(),
      openExternal: vi.fn(),
      directInstall: {
        downloadDirectory,
        fetch: fetchMock as typeof fetch,
        detectGpuName: vi.fn(
          () =>
            new Promise<string | undefined>((resolve) => {
              resolveGpu = resolve;
            }),
        ),
        verifyAuthenticode: vi.fn(),
        runInstaller: vi.fn(),
        readPendingUpdate: () => undefined,
        writePendingUpdate: vi.fn(),
      },
    });

    const pendingStart = updater.startInstall({ requiredCuda: "13.0" });
    await updater.stop();
    resolveGpu("NVIDIA GeForce RTX 5060");

    expect(await pendingStart).toEqual({ ok: false, reason: "failed" });
    expect(fetchMock).not.toHaveBeenCalled();
    expect(updater.installState()).toEqual({ phase: "idle" });
  });
});
