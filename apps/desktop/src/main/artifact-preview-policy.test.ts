import { describe, expect, it } from "vitest";

import {
  artifactPreviewPartition,
  artifactPreviewProxyBypassRules,
  artifactPreviewSessionRoot,
  artifactPreviewUrl,
  classifyArtifactPermission,
  classifyArtifactRequest,
  isApprovedArtifactPreviewUrl,
  isBenchmarkFakeIpAddress,
  isBlockedArtifactRequest,
  isBlockedArtifactRequestAsync,
  isNonPublicIpAddress,
  isWithinPreviewSession,
  matchesServerHostPort,
  resolveAndPinPublicHost,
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

  it("blocks alternate numeric IPv4/IPv6 forms and non-public private, link-local, metadata, and ULA destinations", () => {
    // Alternate numeric IPv4 encodings (integer, hex, octal, shorthand) and zero network
    expect(
      isBlockedArtifactRequest(
        "http://2130706433:7797/v0/rooms",
        isolatedPolicy,
      ),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest(
        "http://0x7f000001:7797/v0/rooms",
        isolatedPolicy,
      ),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest(
        "http://0x7f.0.0.1:7797/v0/rooms",
        isolatedPolicy,
      ),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest(
        "http://0177.0.0.1:7797/v0/rooms",
        isolatedPolicy,
      ),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest("http://127.1:7797/v0/rooms", isolatedPolicy),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest("http://0:7797/v0/rooms", isolatedPolicy),
    ).toBe(true);

    // Private, link-local, cloud metadata, CGNAT, and IPv6 non-public forms
    expect(
      isBlockedArtifactRequest("http://10.0.0.5:8080/internal", isolatedPolicy),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest("http://172.16.0.10:3000/api", isolatedPolicy),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest("http://192.168.1.1/admin", isolatedPolicy),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest(
        "http://169.254.169.254/latest/meta-data/",
        isolatedPolicy,
      ),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest("http://100.64.0.1:8080/", isolatedPolicy),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest("http://[::ffff:7f00:1]:7797/", isolatedPolicy),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest("http://[::127.0.0.1]:7797/", isolatedPolicy),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest(
        "http://[64:ff9b::127.0.0.1]:7797/",
        isolatedPolicy,
      ),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest("http://[fe80::1]:7797/", isolatedPolicy),
    ).toBe(true);
    expect(
      isBlockedArtifactRequest("http://[fd12:3456::1]:7797/", isolatedPolicy),
    ).toBe(true);

    // Direct raw IP helper checks including uncanonicalized forms and public unicast allow
    for (const nonPublic of [
      "0177.0.0.1",
      "0x7f000001",
      "2130706433",
      "127.1",
      "0",
      "10.1.2.3",
      "172.31.255.1",
      "192.168.0.1",
      "169.254.169.254",
      "100.127.0.1",
      "::1",
      "::",
      "::ffff:127.0.0.1",
      "::ffff:7f00:1",
      "::ffff:10.0.0.1",
      "::127.0.0.1",
      "64:ff9b::127.0.0.1",
      "2002:7f00:0001::1",
      "fc00::1",
      "fd00::1",
      "fe80::1%lo0",
      // RFC 2765 IPv4-translated, deprecated IPv4-compatible, Teredo / 2001::/23,
      // documentation, unallocated non-2000::/3, scoped, and unparseable inputs.
      "::ffff:0:127.0.0.1",
      "::ffff:0:169.254.169.254",
      "::ffff:0:93.184.216.34",
      "::93.184.216.34",
      "2001::1",
      "2001:0000:4136:e378:8000:63bf:3fff:fdd2",
      "2001:2::1",
      "2001:20::1",
      "2001:1ff::1",
      "2001:db8::1",
      "3fff::1",
      "3fff:fff::1",
      "fe00::1",
      "1000::1",
      "64:ff9b:0:1::1",
      "64:ff9b:1::1",
      "100::1",
      "2002:a9fe:a9fe::1",
      "2606:4700:4700::1111%eth0",
      "[::1]%lo0",
      "not-an-ip",
      "999.999.999.999",
      "",
    ]) {
      expect(isNonPublicIpAddress(nonPublic)).toBe(true);
    }
    for (const pub of [
      "93.184.216.34",
      "1.1.1.1",
      "172.32.0.1",
      "100.63.255.254",
      "2606:2800:220:1:248:1893:25c8:1946",
      "2001:4860:4860::8888",
      "2001:200::1",
      "::ffff:93.184.216.34",
      "64:ff9b::93.184.216.34",
      "2002:5db8:d822::1",
    ]) {
      expect(isNonPublicIpAddress(pub)).toBe(false);
    }

    // Non-global-unicast / Teredo / IPv4-translated / documentation IPv6 URLs
    // are blocked synchronously before any network request or DNS lookup.
    for (const ipv6Host of [
      "[::ffff:0:127.0.0.1]",
      "[::ffff:0:169.254.169.254]",
      "[2001::1]",
      "[2001:db8::1]",
      "[2001:2::1]",
      "[3fff::1]",
      "[fe00::1]",
      "[1000::1]",
      "[64:ff9b:0:1::1]",
    ]) {
      expect(
        classifyArtifactRequest(`http://${ipv6Host}/secret`, isolatedPolicy),
      ).toEqual({ kind: "block", reason: "non_public_host" });
    }

    // Literal public unicast IP is allowed directly without DNS resolution.
    expect(
      classifyArtifactRequest("https://93.184.216.34/asset.js", isolatedPolicy),
    ).toEqual({ kind: "allow" });
    expect(
      classifyArtifactRequest(
        "https://[2606:4700:4700::1111]/asset.js",
        isolatedPolicy,
      ),
    ).toEqual({ kind: "allow" });
  });

  it("resolves hostnames asynchronously to block DNS loopback/private aliases and fail closed on DNS errors", async () => {
    const dnsMap: Record<string, readonly string[]> = {
      "127.0.0.1.nip.io": ["127.0.0.1"],
      "localtest.me": ["::1"],
      "dual-stack-rebind.example": ["93.184.216.34", "::ffff:127.0.0.1"],
      "10.0.0.1.nip.io": ["10.0.0.1"],
      "metadata-alias.example": ["169.254.169.254"],
      "ipv6-ula-alias.example": ["fd12:3456:789a::1"],
      "teredo-alias.example": ["2001:0000:4136:e378:8000:63bf:3fff:fdd2"],
      "malformed-first.example": ["[::1]%lo0"],
      "malformed-second.example": ["93.184.216.34", "[::1]%lo0"],
      "cdn.jsdelivr.net": ["104.16.86.20", "2606:4700::6810:5614"],
    };
    const calls: string[] = [];
    const resolveHost = async (
      hostname: string,
    ): Promise<readonly string[]> => {
      calls.push(hostname);
      if (hostname === "nxdomain.invalid") {
        throw new Error("ENOTFOUND");
      }
      if (hostname === "empty.invalid") {
        return [];
      }
      return dnsMap[hostname] ?? [];
    };

    // DNS loopback and private aliases are blocked even on arbitrary/blocked ports.
    await expect(
      isBlockedArtifactRequestAsync(
        "http://127.0.0.1.nip.io:7797/v0/rooms",
        isolatedPolicy,
        resolveHost,
      ),
    ).resolves.toEqual({ blocked: true, reason: "resolved_non_public_ip" });
    await expect(
      isBlockedArtifactRequestAsync(
        "ws://localtest.me:7798/ws",
        isolatedPolicy,
        resolveHost,
      ),
    ).resolves.toEqual({ blocked: true, reason: "resolved_non_public_ip" });
    await expect(
      isBlockedArtifactRequestAsync(
        "https://dual-stack-rebind.example/api",
        isolatedPolicy,
        resolveHost,
      ),
    ).resolves.toEqual({ blocked: true, reason: "resolved_non_public_ip" });
    await expect(
      isBlockedArtifactRequestAsync(
        "http://10.0.0.1.nip.io:8080/secret",
        isolatedPolicy,
        resolveHost,
      ),
    ).resolves.toEqual({ blocked: true, reason: "resolved_non_public_ip" });
    await expect(
      isBlockedArtifactRequestAsync(
        "http://metadata-alias.example/latest/meta-data/",
        isolatedPolicy,
        resolveHost,
      ),
    ).resolves.toEqual({ blocked: true, reason: "resolved_non_public_ip" });
    await expect(
      isBlockedArtifactRequestAsync(
        "http://ipv6-ula-alias.example:9000/",
        isolatedPolicy,
        resolveHost,
      ),
    ).resolves.toEqual({ blocked: true, reason: "resolved_non_public_ip" });
    await expect(
      isBlockedArtifactRequestAsync(
        "https://teredo-alias.example/",
        isolatedPolicy,
        resolveHost,
      ),
    ).resolves.toEqual({ blocked: true, reason: "resolved_non_public_ip" });
    await expect(
      isBlockedArtifactRequestAsync(
        "https://malformed-first.example/",
        isolatedPolicy,
        resolveHost,
      ),
    ).resolves.toEqual({ blocked: true, reason: "invalid_resolved_ip" });
    await expect(
      isBlockedArtifactRequestAsync(
        "https://malformed-second.example/",
        isolatedPolicy,
        resolveHost,
      ),
    ).resolves.toEqual({ blocked: true, reason: "invalid_resolved_ip" });

    // Reserved internal suffixes, cloud metadata, and single-label hostnames
    // are blocked before DNS resolution even when Fake-IP proxy mode is on.
    calls.length = 0;
    const fakeIpResolver = async (
      hostname: string,
    ): Promise<readonly string[]> => {
      calls.push(hostname);
      return ["198.18.0.42"];
    };
    for (const internalHost of [
      "metadata.google.internal",
      "metadata.goog",
      "instance-data.ec2.internal",
      "host.docker.internal",
      "localhost.localdomain",
      "printer.local",
      "router.lan",
      "metadata.internal",
      "ipv6-ula.internal",
      "nas.home.arpa",
      "intranet",
      "redis",
    ]) {
      await expect(
        isBlockedArtifactRequestAsync(
          `http://${internalHost}/secret`,
          isolatedPolicy,
          fakeIpResolver,
          { allowProxyFakeIpRange: true },
        ),
      ).resolves.toEqual({ blocked: true, reason: "non_public_host" });
      await expect(
        resolveAndPinPublicHost(internalHost, fakeIpResolver, {
          allowProxyFakeIpRange: true,
        }),
      ).resolves.toEqual({ ok: false, reason: "non_public_host" });
    }
    expect(calls).toEqual([]);

    // DNS lookup errors and empty responses fail closed.
    await expect(
      isBlockedArtifactRequestAsync(
        "https://nxdomain.invalid/app.js",
        isolatedPolicy,
        resolveHost,
      ),
    ).resolves.toEqual({ blocked: true, reason: "dns_lookup_failed" });
    await expect(
      isBlockedArtifactRequestAsync(
        "https://empty.invalid/app.js",
        isolatedPolicy,
        resolveHost,
      ),
    ).resolves.toEqual({ blocked: true, reason: "dns_empty_result" });

    // Public host resolving strictly to global unicast IPs is allowed.
    await expect(
      isBlockedArtifactRequestAsync(
        "https://cdn.jsdelivr.net/npm/three@0.170.0/build/three.module.js",
        isolatedPolicy,
        resolveHost,
      ),
    ).resolves.toEqual({ blocked: false });

    // Active isolated preview origin (even on loopback or LAN) skips DNS entirely.
    calls.length = 0;
    await expect(
      isBlockedArtifactRequestAsync(
        "http://127.0.0.1:7799/v0/document-previews/tok/app.js",
        isolatedPolicy,
        resolveHost,
      ),
    ).resolves.toEqual({ blocked: false });
    await expect(
      isBlockedArtifactRequestAsync(
        "http://192.168.1.50:7799/v0/document-previews/tok/app.js",
        {
          serverUrl: "http://192.168.1.50:3100",
          allowedPreviewOrigins: new Set(["http://192.168.1.50:7799"]),
          blockedLoopbackPorts: new Set([3100]),
        },
        resolveHost,
      ),
    ).resolves.toEqual({ blocked: false });
    expect(calls).toEqual([]);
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
    // Unrecognized, mixed unknown, or missing mediaTypes must fail closed even
    // on permission requests (never falling through to screen capture).
    expect(
      classifyArtifactPermission("media", {
        mediaTypes: ["unknown"],
        isRequest: true,
      }),
    ).toEqual({ kind: "deny" });
    expect(
      classifyArtifactPermission("media", {
        mediaTypes: ["video", "unknown"],
        isRequest: true,
      }),
    ).toEqual({ kind: "deny" });
    expect(classifyArtifactPermission("media", { isRequest: true })).toEqual({
      kind: "deny",
    });
    // Permission checks with unknown/empty mediaType fail closed.
    expect(classifyArtifactPermission("media")).toEqual({ kind: "deny" });
    expect(classifyArtifactPermission("media", { mediaTypes: [] })).toEqual({
      kind: "deny",
    });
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

  it("enforces strict direct DNS pinning while scoping Clash Fake-IP 198.18.0.0/15 strictly to non-literal proxied domains", async () => {
    expect(isBenchmarkFakeIpAddress("198.18.0.1")).toBe(true);
    expect(isBenchmarkFakeIpAddress("198.19.255.254")).toBe(true);
    expect(isBenchmarkFakeIpAddress("93.184.216.34")).toBe(false);
    expect(isNonPublicIpAddress("198.18.0.1")).toBe(true);

    // Direct mode blocks 198.18.0.0/15 both as literal IP and as DNS answer.
    expect(
      await resolveAndPinPublicHost("198.18.0.1", async () => [
        "93.184.216.34",
      ]),
    ).toEqual({ ok: false, reason: "non_public_host" });
    expect(
      await resolveAndPinPublicHost("google.com", async () => ["198.18.0.42"]),
    ).toEqual({ ok: false, reason: "resolved_non_public_ip" });

    // Upstream proxy mode allows non-literal domain DNS answers in 198.18.0.0/15
    // (Clash Fake-IP), while still blocking literal 198.18.x.x and any mixed or
    // loopback/private/metadata DNS answer.
    expect(
      await resolveAndPinPublicHost(
        "198.18.0.42",
        async () => ["93.184.216.34"],
        { allowProxyFakeIpRange: true },
      ),
    ).toEqual({ ok: false, reason: "non_public_host" });
    expect(
      await resolveAndPinPublicHost("google.com", async () => ["198.18.0.42"], {
        allowProxyFakeIpRange: true,
      }),
    ).toEqual({
      ok: true,
      address: "198.18.0.42",
      family: 4,
      isLiteralIp: false,
    });
    expect(
      await resolveAndPinPublicHost(
        "mixed-evil.example",
        async () => ["198.18.0.42", "127.0.0.1"],
        { allowProxyFakeIpRange: true },
      ),
    ).toEqual({ ok: false, reason: "resolved_non_public_ip" });
    expect(
      await resolveAndPinPublicHost(
        "metadata.nip.io",
        async () => ["169.254.169.254"],
        { allowProxyFakeIpRange: true },
      ),
    ).toEqual({ ok: false, reason: "resolved_non_public_ip" });
    // Non-first malformed or non-global-unicast resolved entries fail closed.
    expect(
      await resolveAndPinPublicHost("bad-second.example", async () => [
        "93.184.216.34",
        "[::1]%lo0",
      ]),
    ).toEqual({ ok: false, reason: "invalid_resolved_ip" });
    expect(
      await resolveAndPinPublicHost(
        "bad-second-fakeip.example",
        async () => ["198.18.0.42", "not-an-ip"],
        { allowProxyFakeIpRange: true },
      ),
    ).toEqual({ ok: false, reason: "invalid_resolved_ip" });
    expect(
      await resolveAndPinPublicHost("ipv4-translated.example", async () => [
        "::ffff:0:127.0.0.1",
      ]),
    ).toEqual({ ok: false, reason: "resolved_non_public_ip" });
    expect(
      await resolveAndPinPublicHost("teredo.example", async () => [
        "2001:0000:4136:e378:8000:63bf:3fff:fdd2",
      ]),
    ).toEqual({ ok: false, reason: "resolved_non_public_ip" });

    // Control characters and whitespace in hostnames are rejected fail-closed.
    expect(
      await resolveAndPinPublicHost("evil.com\r\nX-Injected: 1", async () => [
        "93.184.216.34",
      ]),
    ).toEqual({ ok: false, reason: "invalid_host" });

    // Proxy bypass rules disable implicit loopback bypass and allow only preview origin.
    expect(artifactPreviewProxyBypassRules("http://127.0.0.1:7799")).toBe(
      "<-loopback>,127.0.0.1:7799",
    );
    expect(
      matchesServerHostPort("127.0.0.1", 7797, "http://127.0.0.1:7797"),
    ).toBe(true);
  });

  it("enforces approved preview origins and rejects spoofed external or unapproved-port /v0/document-previews/ URLs", () => {
    const policy = {
      serverUrl: "http://127.0.0.1:7797",
      approvedPreviewOrigins: new Set(["http://127.0.0.1:7799"]),
    };
    expect(
      isApprovedArtifactPreviewUrl(
        "http://127.0.0.1:7799/v0/document-previews/tok-1/index.html",
        policy,
      ),
    ).toBe("http://127.0.0.1:7799/v0/document-previews/tok-1/index.html");
    expect(
      isApprovedArtifactPreviewUrl(
        "http://127.0.0.1:7797/v0/document-previews/tok-1/index.html",
        policy,
      ),
    ).toBe("http://127.0.0.1:7797/v0/document-previews/tok-1/index.html");
    expect(
      isApprovedArtifactPreviewUrl(
        "https://attacker.example/v0/document-previews/tok-1/index.html",
        policy,
      ),
    ).toBeUndefined();
    expect(
      isApprovedArtifactPreviewUrl(
        "http://127.0.0.1:8888/v0/document-previews/tok-1/index.html",
        policy,
      ),
    ).toBeUndefined();
    expect(
      isApprovedArtifactPreviewUrl(
        "http://127.0.0.1:7799/v0/document-previews/tok-1/index.html",
        { serverUrl: undefined },
      ),
    ).toBeUndefined();
  });
});
