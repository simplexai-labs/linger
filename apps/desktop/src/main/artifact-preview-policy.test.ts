import { describe, expect, it } from "vitest";

import {
  artifactPreviewPartition,
  artifactPreviewSessionRoot,
  artifactPreviewUrl,
  classifyArtifactPermission,
  isBlockedArtifactRequest,
  isWithinPreviewSession,
  sameDocumentUrl,
  sanitizeArtifactDisplayName,
  sanitizeArtifactDisplaySourceTitle,
} from "./artifact-preview-policy.js";

describe("artifact preview URL and session boundary helpers", () => {
  it("generates non-persistent in-memory partitions isolated per preview instance", () => {
    const a = artifactPreviewPartition("1-aaaa");
    const b = artifactPreviewPartition("2-bbbb");
    expect(a).not.toBe(b);
    expect(a.startsWith("persist:")).toBe(false);
    expect(b.startsWith("persist:")).toBe(false);
    expect(a).toBe("linger-artifact-1-aaaa");
  });

  it("accepts only http(s) document preview capability URLs without credentials", () => {
    expect(
      artifactPreviewUrl(
        "http://127.0.0.1:7799/v0/document-previews/tok-123/index.html?v=1",
      ),
    ).toBe("http://127.0.0.1:7799/v0/document-previews/tok-123/index.html?v=1");
    expect(
      artifactPreviewUrl(
        "https://preview.heylinger.com/v0/document-previews/tok-123/dir/app.html",
      ),
    ).toBe(
      "https://preview.heylinger.com/v0/document-previews/tok-123/dir/app.html",
    );

    expect(artifactPreviewUrl("http://127.0.0.1:7799/healthz")).toBeUndefined();
    expect(
      artifactPreviewUrl("http://127.0.0.1:7799/v0/document-previews/tok-123/"),
    ).toBeUndefined();
    expect(
      artifactPreviewUrl(
        "http://user:pass@127.0.0.1:7799/v0/document-previews/tok-123/index.html",
      ),
    ).toBeUndefined();
    expect(
      artifactPreviewUrl("file:///tmp/v0/document-previews/tok/index.html"),
    ).toBeUndefined();
    expect(
      artifactPreviewUrl("blob:http://127.0.0.1:3100/abc-def"),
    ).toBeUndefined();
    expect(artifactPreviewUrl(null)).toBeUndefined();
  });

  it("derives session root, compares document URLs, and rejects traversal or sibling token navigation", () => {
    const root = artifactPreviewSessionRoot(
      "http://127.0.0.1:7799/v0/document-previews/tok-a/sub/index.html",
    );
    expect(root).toBe("http://127.0.0.1:7799/v0/document-previews/tok-a/");

    expect(
      sameDocumentUrl(
        "http://127.0.0.1:7799/v0/document-previews/tok-a/index.html?x=1#top",
        "http://127.0.0.1:7799/v0/document-previews/tok-a/index.html?x=2",
      ),
    ).toBe(true);
    expect(
      sameDocumentUrl(
        "http://127.0.0.1:7799/v0/document-previews/tok-a/index.html",
        "http://127.0.0.1:7799/v0/document-previews/tok-a/other.html",
      ),
    ).toBe(false);

    expect(
      isWithinPreviewSession(
        "http://127.0.0.1:7799/v0/document-previews/tok-a/other.html#sec",
        root!,
      ),
    ).toBe(true);
    expect(
      isWithinPreviewSession(
        "http://127.0.0.1:7799/v0/document-previews/tok-b/index.html",
        root!,
      ),
    ).toBe(false);
    expect(
      isWithinPreviewSession(
        "http://127.0.0.1:7799/v0/document-previews/tok-a/../tok-b/index.html",
        root!,
      ),
    ).toBe(false);
    expect(isWithinPreviewSession("https://example.com/docs", root!)).toBe(
      false,
    );
  });

  it("sanitizes artifact filenames for permission dialogs", () => {
    expect(sanitizeArtifactDisplayName("report/../../demo.html")).toBe(
      "demo.html",
    );
    expect(sanitizeArtifactDisplayName("camera\u202e\n\tdemo.html")).toBe(
      "camerademo.html",
    );
    expect(
      sanitizeArtifactDisplayName(
        "",
        "http://127.0.0.1:7799/v0/document-previews/tok/my%20app.html",
      ),
    ).toBe("my app.html");
    expect(sanitizeArtifactDisplayName(undefined)).toBe("preview.html");
  });
});

describe("isBlockedArtifactRequest SSRF guard", () => {
  const isolatedPolicy = {
    serverUrl: "http://127.0.0.1:3100",
    allowedPreviewOrigins: new Set(["http://127.0.0.1:7799"]),
    blockedLoopbackPorts: new Set([3100, 7797, 7798, 5432, 7880]),
  };

  it("allows active isolated preview origin, synthetic schemes, and public web APIs/CDNs", () => {
    expect(
      isBlockedArtifactRequest(
        "http://127.0.0.1:7799/v0/document-previews/tok/app.js",
        isolatedPolicy,
      ),
    ).toBe(false);
    expect(
      isBlockedArtifactRequest(
        "https://cdn.jsdelivr.net/npm/three@0.170.0/build/three.module.js",
        isolatedPolicy,
      ),
    ).toBe(false);
    expect(
      isBlockedArtifactRequest(
        "https://api.github.com/repos/foo/bar",
        isolatedPolicy,
      ),
    ).toBe(false);
    expect(
      isBlockedArtifactRequest(
        "blob:http://127.0.0.1:7799/1234",
        isolatedPolicy,
      ),
    ).toBe(false);
    expect(
      isBlockedArtifactRequest("data:image/png;base64,AAAA", isolatedPolicy),
    ).toBe(false);
    expect(isBlockedArtifactRequest("about:blank", isolatedPolicy)).toBe(false);
  });

  it("blocks main server origin, loopback internal ports across aliases (including trailing DNS root dots), and non-web schemes", () => {
    expect(
      isBlockedArtifactRequest(
        "http://127.0.0.1:3100/v0/rooms",
        isolatedPolicy,
      ),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest(
        "http://localhost:3100/v0/rooms",
        isolatedPolicy,
      ),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest(
        "http://localhost.:3100/v0/rooms",
        isolatedPolicy,
      ),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest(
        "http://localhost.:7797/v0/rooms",
        isolatedPolicy,
      ),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest("ws://localhost.:7798/ws", isolatedPolicy),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest(
        "http://sub.localhost.:7797/v0/rooms",
        isolatedPolicy,
      ),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest("http://[::1]:3100/v0/rooms", isolatedPolicy),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest(
        "http://[::ffff:127.0.0.1]:7797/v0/rooms",
        isolatedPolicy,
      ),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest(
        "http://127.0.0.1:7797/v0/rooms",
        isolatedPolicy,
      ),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest("ws://127.0.0.1:7798/ws", isolatedPolicy),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest("http://0.0.0.0:7797/v0/rooms", isolatedPolicy),
    ).toBe(true);
    expect(isBlockedArtifactRequest("file:///etc/passwd", isolatedPolicy)).toBe(
      true,
    );
    expect(
      isBlockedArtifactRequest("app://shell/index.html", isolatedPolicy),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest(
        "devtools://devtools/bundled/inspector.html",
        isolatedPolicy,
      ),
    ).toBe(true);
  });

  it("restricts legacy unisolated deployments to preview paths only on main server origin (including trailing dot and WebSockets)", () => {
    const legacyPolicy = {
      serverUrl: "https://linger.example",
      allowedPreviewOrigins: new Set(["https://linger.example"]),
      blockedLoopbackPorts: new Set<number>(),
    };
    expect(
      isBlockedArtifactRequest(
        "https://linger.example/v0/document-previews/tok/index.html",
        legacyPolicy,
      ),
    ).toBe(false);
    expect(
      isBlockedArtifactRequest("https://linger.example/v0/rooms", legacyPolicy),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest(
        "https://linger.example./v0/rooms",
        legacyPolicy,
      ),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest("wss://linger.example/v0/events", legacyPolicy),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest("wss://linger.example./v0/events", legacyPolicy),
    ).toBe(true);
  });
});

describe("classifyArtifactPermission", () => {
  it("auto-allows low-risk ergonomic permissions", () => {
    expect(classifyArtifactPermission("fullscreen")).toEqual({ kind: "allow" });
    expect(classifyArtifactPermission("pointerLock")).toEqual({
      kind: "allow",
    });
    expect(classifyArtifactPermission("clipboard-sanitized-write")).toEqual({
      kind: "allow",
    });
    expect(classifyArtifactPermission("mediaKeySystem")).toEqual({
      kind: "allow",
    });
  });

  it("requires explicit user confirmation for camera, microphone, screen, and privacy permissions", () => {
    expect(
      classifyArtifactPermission("media", { mediaTypes: ["video"] }),
    ).toEqual({ kind: "prompt", scopes: ["camera"] });
    expect(
      classifyArtifactPermission("media", { mediaTypes: ["audio"] }),
    ).toEqual({ kind: "prompt", scopes: ["microphone"] });
    expect(
      classifyArtifactPermission("media", {
        mediaTypes: ["video", "audio"],
        isRequest: true,
      }),
    ).toEqual({ kind: "prompt", scopes: ["camera", "microphone"] });
    // Electron <=44 reports getDisplayMedia() as "media" with empty mediaTypes
    // in setPermissionRequestHandler before setDisplayMediaRequestHandler runs;
    // classify it strictly as "screen" so camera/mic are never prompted or granted.
    expect(
      classifyArtifactPermission("media", { mediaTypes: [], isRequest: true }),
    ).toEqual({ kind: "prompt", scopes: ["screen"] });
    // Permission checks with unknown/empty mediaType fail closed.
    expect(classifyArtifactPermission("media")).toEqual({ kind: "deny" });
    expect(classifyArtifactPermission("display-capture")).toEqual({
      kind: "prompt",
      scopes: ["screen"],
    });
    expect(classifyArtifactPermission("geolocation")).toEqual({
      kind: "prompt",
      scopes: ["geolocation"],
    });
    expect(classifyArtifactPermission("notifications")).toEqual({
      kind: "prompt",
      scopes: ["notifications"],
    });
    expect(classifyArtifactPermission("clipboard-read")).toEqual({
      kind: "prompt",
      scopes: ["clipboard_read"],
    });
    expect(classifyArtifactPermission("midi")).toEqual({
      kind: "prompt",
      scopes: ["midi"],
    });
  });

  it("denies unknown or privileged permissions fail-closed", () => {
    expect(classifyArtifactPermission("openExternal")).toEqual({
      kind: "deny",
    });
    expect(classifyArtifactPermission("hid")).toEqual({ kind: "deny" });
    expect(classifyArtifactPermission("usb")).toEqual({ kind: "deny" });
  });

  it("sanitizes display source titles without collapsing distinct path segments", () => {
    expect(sanitizeArtifactDisplaySourceTitle("a/index.html")).toBe(
      "a/index.html",
    );
    expect(sanitizeArtifactDisplaySourceTitle("b/index.html")).toBe(
      "b/index.html",
    );
    expect(sanitizeArtifactDisplaySourceTitle("  My\u0007\nWindow  ")).toBe(
      "My Window",
    );
  });
});
