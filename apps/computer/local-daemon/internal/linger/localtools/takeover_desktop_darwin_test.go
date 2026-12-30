//go:build darwin

package localtools

import (
	"encoding/binary"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func writeFakeMachOHelper(t *testing.T, dir, name string, markers ...string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	buf := make([]byte, 4)
	binary.BigEndian.PutUint32(buf, 0xcffaedfe) // MH_MAGIC_64 (arm64/x86_64 Mach-O)
	for _, m := range markers {
		buf = append(buf, 0)
		buf = append(buf, []byte(m)...)
	}
	if err := os.WriteFile(path, buf, 0o700); err != nil {
		t.Fatalf("write fake Mach-O helper: %v", err)
	}
	return path
}

func TestMacDesktopTakeoverMixedVersionCapabilityGate(t *testing.T) {
	origDiscover := macQueryDiscoverBundledHelper
	origSwiftc := macQuerySwiftcPath
	t.Cleanup(func() {
		macQueryDiscoverBundledHelper = origDiscover
		macQuerySwiftcPath = origSwiftc
		resetMacQueryHelperForTest()
	})
	resetMacQueryHelperForTest()

	dir := t.TempDir()
	fakeSwiftc := filepath.Join(dir, "fake-swiftc")
	if err := os.WriteFile(fakeSwiftc, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatalf("write fake swiftc: %v", err)
	}
	macQuerySwiftcPath = fakeSwiftc

	// 0. Missing bundled helper MUST disable desktop takeover even when swiftc is available
	//    (because the compiled mac-cg-query fallback deliberately omits ScreenCaptureKit).
	macQueryDiscoverBundledHelper = func() string { return "" }
	if desktopWindowTakeoverSupported() {
		t.Fatal("desktopWindowTakeoverSupported() = true with missing bundled helper and swiftc present, want false")
	}

	// 0b. Pre---query-daemon bundled Mach-O helper MUST fail closed even when swiftc is available.
	preDaemonBin := writeFakeMachOHelper(t, dir, "pre-daemon-helper", windowShareCaptureFrameMarker)
	macQueryDiscoverBundledHelper = func() string { return preDaemonBin }
	if desktopWindowTakeoverSupported() {
		t.Fatal("desktopWindowTakeoverSupported() = true with pre---query-daemon bundled helper, want false")
	}

	// 0c. Pre-capture_frame bundled Mach-O helper (has query-daemon + desktop takeover
	//     but lacks ScreenCaptureKit capture_frame marker) MUST fail closed.
	preCaptureBin := writeFakeMachOHelper(t, dir, "pre-capture-helper", macCGQueryProtocol, "window_inject_input")
	macQueryDiscoverBundledHelper = func() string { return preCaptureBin }
	if desktopWindowTakeoverSupported() {
		t.Fatal("desktopWindowTakeoverSupported() = true with pre-capture_frame bundled helper, want false")
	}

	// 1. Older bundled Mach-O helper (pre-desktop-takeover) has linger-cg-query-v1
	//    and capture_frame marker but lacks window_inject_input -> MUST disable desktop takeover.
	oldBin := writeFakeMachOHelper(t, dir, "old-helper", macCGQueryProtocol, windowShareCaptureFrameMarker, "window_display_info")
	macQueryDiscoverBundledHelper = func() string { return oldBin }
	oldCaps := inspectMacHelperBinary(oldBin)
	if !oldCaps.queryDaemon || !oldCaps.captureFrame {
		t.Fatalf("old helper caps = %+v, want queryDaemon=true captureFrame=true", oldCaps)
	}
	if oldCaps.desktopTakeover {
		t.Fatal("old helper without window_inject_input must fail desktopTakeover capability check")
	}
	if desktopWindowTakeoverSupported() {
		t.Fatal("desktopWindowTakeoverSupported() = true with older bundled helper, want false")
	}

	// 2. Updated bundled Mach-O helper containing linger-cg-query-v1, window_inject_input,
	//    and windowShareCaptureFrameMarker enables desktop takeover, and capabilities
	//    are cached under bundledCandidateKey(path).
	newBin := writeFakeMachOHelper(t, dir, "new-helper", macCGQueryProtocol, "window_inject_input", windowShareCaptureFrameMarker)
	macQueryDiscoverBundledHelper = func() string { return newBin }
	if caps := inspectMacHelperBinary(newBin); !caps.queryDaemon || !caps.desktopTakeover || !caps.captureFrame {
		t.Fatalf("new helper caps = %+v, want all true", caps)
	}
	if !desktopWindowTakeoverSupported() {
		t.Fatal("desktopWindowTakeoverSupported() = false with updated bundled helper, want true")
	}
	if key, ok := bundledCandidateKey(newBin); !ok {
		t.Fatal("expected bundledCandidateKey for newBin")
	} else {
		defaultMacCGQueryClient.mu.Lock()
		cached, hit := defaultMacCGQueryClient.bundledCaps[key]
		defaultMacCGQueryClient.mu.Unlock()
		if !hit || !cached.queryDaemon || !cached.desktopTakeover || !cached.captureFrame {
			t.Fatalf("expected cached bundledCaps[%q] = {true, true, true}, got (%+v, hit=%v)", key, cached, hit)
		}
	}

	// 3. Running legacy helper that omits capabilities in its ready banner and
	//    answers unsupported_op to window_input_probe MUST disable desktop takeover
	//    and map unsupported_op to 410 BROWSER_TAKEOVER_GONE (never 409 FRAME_STALE).
	resetMacQueryHelperForTest()
	legacyScript := filepath.Join(dir, "legacy-query-daemon.sh")
	scriptBody := `#!/bin/sh
# ` + windowShareCaptureFrameMarker + `
printf '{"ready":"linger-cg-query-v1"}\n'
while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9][0-9]*\).*/\1/p')
  if [ -n "$id" ]; then
    printf '{"id":%s,"ok":false,"error":"unsupported_op"}\n' "$id"
  fi
done
`
	if err := os.WriteFile(legacyScript, []byte(scriptBody), 0o700); err != nil {
		t.Fatalf("write legacy script: %v", err)
	}
	macQueryDiscoverBundledHelper = func() string { return legacyScript }
	macQuerySwiftcPath = ""

	backend := &macDesktopWindowBackend{}
	_, err := backend.probe(t.Context(), 420, 9001)
	berr, ok := asTakeoverBridgeErr(err)
	if !ok || berr.HTTPStatus != http.StatusGone || berr.Code != "BROWSER_TAKEOVER_GONE" {
		t.Fatalf("probe against legacy helper = (%+v, err=%v), want 410 BROWSER_TAKEOVER_GONE", berr, err)
	}
	if desktopWindowTakeoverSupported() {
		t.Fatal("desktopWindowTakeoverSupported() = true with running legacy helper, want false")
	}

	// 4. Running updated bundled helper that advertises capabilities: ["desktop_takeover_v1"]
	//    and carries the capture_frame marker reports desktopWindowTakeoverSupported() == true,
	//    whereas an unbundled compiled fallback process advertising desktop_takeover_v1 must return false.
	resetMacQueryHelperForTest()
	modernScript := filepath.Join(dir, "modern-query-daemon.sh")
	modernBody := `#!/bin/sh
# ` + windowShareCaptureFrameMarker + `
printf '{"ready":"linger-cg-query-v1","capabilities":["desktop_takeover_v1"]}\n'
while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9][0-9]*\).*/\1/p')
  if [ -n "$id" ]; then
    printf '{"id":%s,"ok":true,"result":42.5}\n' "$id"
  fi
done
`
	if err := os.WriteFile(modernScript, []byte(modernBody), 0o700); err != nil {
		t.Fatalf("write modern script: %v", err)
	}
	macQueryDiscoverBundledHelper = func() string { return modernScript }
	secs, err := queryMacHIDIdleSeconds(t.Context())
	if err != nil || secs != 42.5 {
		t.Fatalf("queryMacHIDIdleSeconds against modern script = (%v, %v), want (42.5, nil)", secs, err)
	}
	if !desktopWindowTakeoverSupported() {
		t.Fatal("desktopWindowTakeoverSupported() = false with running modern bundled helper advertising desktop_takeover_v1, want true")
	}
	// Simulate an unbundled compiled-fallback process advertising desktop_takeover_v1:
	// desktopWindowTakeoverSupported() MUST fail closed to false.
	defaultMacCGQueryClient.mu.Lock()
	if defaultMacCGQueryClient.proc != nil {
		defaultMacCGQueryClient.proc.bundled = false
	}
	defaultMacCGQueryClient.mu.Unlock()
	if desktopWindowTakeoverSupported() {
		t.Fatal("desktopWindowTakeoverSupported() = true with unbundled compiled fallback proc, want false")
	}
}

func TestMacCGQuerySwiftCRLFAndCapabilityBannerInvariants(t *testing.T) {
	t.Parallel()
	wsDir := filepath.Join("..", "..", "..", "..", "..", "desktop", "packaging", "mac")
	wsRaw, err := os.ReadFile(filepath.Join(wsDir, "linger-window-share.swift"))
	if err != nil {
		t.Fatalf("read linger-window-share.swift: %v", err)
	}
	takeoverRaw, err := os.ReadFile(filepath.Join(wsDir, "DesktopTakeover.swift"))
	if err != nil {
		t.Fatalf("read DesktopTakeover.swift: %v", err)
	}
	if strings.Contains(macCGQuerySwiftSource, "desktop_takeover_v1") ||
		strings.Contains(macCGQuerySwiftSource, "macCGQueryDesktopTakeoverCapability") {
		t.Fatal("mac_cg_query_darwin.swift fallback must not advertise desktop_takeover_v1")
	}
	if !strings.Contains(string(wsRaw), "extraCapabilities: [macCGQueryDesktopTakeoverCapability]") {
		t.Fatal("linger-window-share.swift must advertise desktop_takeover_v1 capability in ready banner")
	}
	if !strings.Contains(string(takeoverRaw), `let macCGQueryDesktopTakeoverCapability = "desktop_takeover_v1"`) {
		t.Fatal("DesktopTakeover.swift must define desktop_takeover_v1 capability constant")
	}
	if !strings.Contains(string(takeoverRaw), "if ch == 13 && idx + 1 < utf16.count && utf16[idx + 1] == 10") {
		t.Fatal("DesktopTakeover.swift must collapse CRLF pairs into a single Return keystroke")
	}
}

func TestMacCGQueryAndWindowShareSwiftTypecheck(t *testing.T) {
	tc, ok := defaultMacCGQueryClient.resolveDeveloperToolchain(t.Context())
	if !ok {
		t.Skip("Xcode / Command Line Tools swiftc + MacOSX.sdk unavailable on this Darwin host")
	}
	probeFile := filepath.Join(t.TempDir(), "probe.swift")
	if err := os.WriteFile(probeFile, []byte("import Foundation\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(t.Context(), tc.swiftcPath, "-sdk", tc.sdkPath, "-typecheck", probeFile).CombinedOutput(); err != nil {
		t.Skipf("host swiftc/SDK toolchain cannot typecheck Foundation (%v): %s", err, strings.TrimSpace(string(out)))
	}
	if out, err := exec.CommandContext(
		t.Context(),
		tc.swiftcPath,
		"-sdk", tc.sdkPath,
		"-typecheck",
		"mac_cg_query_darwin.swift",
	).CombinedOutput(); err != nil {
		t.Fatalf("swiftc -typecheck embedded query helper failed: %v\n%s", err, out)
	}
	wsDir := filepath.Join("..", "..", "..", "..", "..", "desktop", "packaging", "mac")
	if out, err := exec.CommandContext(
		t.Context(),
		tc.swiftcPath,
		"-sdk", tc.sdkPath,
		"-typecheck",
		filepath.Join(wsDir, "linger-window-share.swift"),
		filepath.Join(wsDir, "FloatingPIP.swift"),
		filepath.Join(wsDir, "DesktopTakeover.swift"),
	).CombinedOutput(); err != nil {
		t.Fatalf("swiftc -typecheck packaged window-share helper failed: %v\n%s", err, out)
	}
}
