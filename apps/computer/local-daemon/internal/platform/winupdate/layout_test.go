package winupdate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCompareSemver(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"0.2.9", "0.2.8", 1},
		{"0.2.9", "0.2.9", 0},
		{"0.2.8", "0.2.9", -1},
		{"0.2.9", "0.2.9-canary.13", 1},
		{"0.2.9-canary.13", "0.2.9-canary.2", 1},
		{"0.2.9-canary.2", "0.2.9-canary.13", -1},
		{"0.2.9-beta.1", "0.2.9-alpha.9", 1},
		{"0.2.9-1", "0.2.9-alpha", -1},
		{"1.0.0", "0.99.99", 1},
	}
	for _, tc := range cases {
		if got := CompareSemver(tc.a, tc.b); got != tc.want {
			t.Errorf("CompareSemver(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestIsValidAppDirNameAndExtractVersion(t *testing.T) {
	valid := map[string]string{
		"app-0.2.9":                           "0.2.9",
		"app-0.2.9-canary.13":                 "0.2.9-canary.13",
		"app-0.2.9-rc-1.2":                    "0.2.9-rc-1.2",
		"app-0.2.9-1700000000000":             "0.2.9",
		"app-0.2.9-canary.13-1700000000000-1": "0.2.9-canary.13",
	}
	for name, wantVer := range valid {
		if !IsValidAppDirName(name) {
			t.Errorf("expected valid app dir name %q", name)
		}
		gotVer, ok := ExtractVersionFromAppDir(name)
		if !ok || gotVer != wantVer {
			t.Errorf("ExtractVersionFromAppDir(%q) = (%q, %v), want (%q, true)", name, gotVer, ok, wantVer)
		}
	}

	invalidSemver := []string{
		"app-1.2.3-beta.",
		"app-1.2.3-beta-",
		"app-1.2.3-.beta",
		"app-1.2.3-alpha..1",
		"app-1.2.3-",
		"app-1.2.3-beta.-1700000000000",
	}
	for _, name := range invalidSemver {
		if gotVer, ok := ExtractVersionFromAppDir(name); ok {
			t.Errorf("ExtractVersionFromAppDir(%q) = (%q, true), want invalid", name, gotVer)
		}
	}

	invalid := []string{
		"",
		"app-",
		"app-../evil",
		"app-0.2.9/sub",
		`app-0.2.9\sub`,
		"Linger",
		"../app-0.2.9",
		"app-..0.2.9",
	}
	for _, name := range invalid {
		if IsValidAppDirName(name) {
			t.Errorf("expected invalid app dir name %q", name)
		}
	}
}

func TestResolveActiveVersionDirPointerAndFallback(t *testing.T) {
	installDir := t.TempDir()
	mkVersion := func(dirName string) string {
		dir := filepath.Join(installDir, dirName)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "Linger.exe"), []byte("MZ"), 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	vOld := mkVersion("app-0.2.8")
	vCanary := mkVersion("app-0.2.9-canary.13")
	vNew := mkVersion("app-0.2.9")
	// Directory without Linger.exe must be ignored.
	if err := os.MkdirAll(filepath.Join(installDir, "app-9.9.9"), 0o755); err != nil {
		t.Fatal(err)
	}

	validate := func(dir, exe string) bool {
		info, err := os.Stat(exe)
		return err == nil && info.Mode().IsRegular()
	}

	// 1. Valid current.json selects explicit pointer even if newer dir exists.
	ptrBytes, err := MarshalCurrentPointer("0.2.8", "app-0.2.8")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(installDir, CurrentPointerFileName), ptrBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	gotDir, gotVer, err := ResolveActiveVersionDir(installDir, nil, validate)
	if err != nil {
		t.Fatalf("ResolveActiveVersionDir failed: %v", err)
	}
	if gotDir != vOld || gotVer != "0.2.8" {
		t.Fatalf("got (%s, %s), want (%s, 0.2.8)", gotDir, gotVer, vOld)
	}

	// 2. Corrupt current.json falls back to highest valid semver (0.2.9 > 0.2.9-canary.13 > 0.2.8).
	if err := os.WriteFile(filepath.Join(installDir, CurrentPointerFileName), []byte("{corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	gotDir, gotVer, err = ResolveActiveVersionDir(installDir, nil, validate)
	if err != nil {
		t.Fatalf("fallback ResolveActiveVersionDir failed: %v", err)
	}
	if gotDir != vNew || gotVer != "0.2.9" {
		t.Fatalf("fallback got (%s, %s), want (%s, 0.2.9)", gotDir, gotVer, vNew)
	}

	// 3. Removing 0.2.9 falls back to 0.2.9-canary.13 over 0.2.8.
	if err := os.RemoveAll(vNew); err != nil {
		t.Fatal(err)
	}
	gotDir, gotVer, err = ResolveActiveVersionDir(installDir, nil, validate)
	if err != nil {
		t.Fatalf("canary fallback failed: %v", err)
	}
	if gotDir != vCanary || gotVer != "0.2.9-canary.13" {
		t.Fatalf("canary fallback got (%s, %s), want (%s, 0.2.9-canary.13)", gotDir, gotVer, vCanary)
	}

	// 4. Traversal dir in current.json is rejected and triggers safe fallback.
	badPtr := []byte(`{"schema":1,"version":"9.9.9","dir":"../outside"}`)
	if err := os.WriteFile(filepath.Join(installDir, CurrentPointerFileName), badPtr, 0o644); err != nil {
		t.Fatal(err)
	}
	gotDir, gotVer, err = ResolveActiveVersionDir(installDir, nil, validate)
	if err != nil {
		t.Fatalf("traversal fallback failed: %v", err)
	}
	if gotDir != vCanary || gotVer != "0.2.9-canary.13" {
		t.Fatalf("traversal fallback got (%s, %s), want (%s, 0.2.9-canary.13)", gotDir, gotVer, vCanary)
	}
}

func TestChooseTargetAppDir(t *testing.T) {
	installDir := t.TempDir()
	now := time.UnixMilli(1700000000123)

	name, full, err := ChooseTargetAppDir(installDir, "0.2.9", now)
	if err != nil {
		t.Fatalf("ChooseTargetAppDir failed: %v", err)
	}
	if name != "app-0.2.9" || full != filepath.Join(installDir, "app-0.2.9") {
		t.Fatalf("unexpected target (%q, %q)", name, full)
	}

	// Existing removable directory is reused cleanly when not protected.
	if err := os.MkdirAll(full, 0o755); err != nil {
		t.Fatal(err)
	}
	name2, _, err := ChooseTargetAppDir(installDir, "0.2.9", now)
	if err != nil || name2 != "app-0.2.9" {
		t.Fatalf("expected clean reuse of removable app-0.2.9, got (%q, %v)", name2, err)
	}

	// Protected active directory must NEVER be deleted; fall back to timestamped suffix.
	if err := os.MkdirAll(full, 0o755); err != nil {
		t.Fatal(err)
	}
	activeMarker := filepath.Join(full, "Linger.exe")
	if err := os.WriteFile(activeMarker, []byte("active"), 0o644); err != nil {
		t.Fatal(err)
	}
	name3, full3, err := ChooseTargetAppDir(installDir, "0.2.9", now, full)
	if err != nil {
		t.Fatalf("ChooseTargetAppDir with protected active dir failed: %v", err)
	}
	if name3 != "app-0.2.9-1700000000123" || full3 != filepath.Join(installDir, name3) {
		t.Fatalf("expected timestamped fallback dir, got (%q, %q)", name3, full3)
	}
	if _, err := os.Stat(activeMarker); err != nil {
		t.Fatalf("protected active directory was deleted: %v", err)
	}
}

func TestSweepLegacyResourcesApp(t *testing.T) {
	installDir := t.TempDir()
	nativeFile := filepath.Join(installDir, "resources", "app", "dist", "installer", "native", "postgres.tar.zst")
	if err := os.MkdirAll(filepath.Dir(nativeFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nativeFile, []byte("heavy"), 0o644); err != nil {
		t.Fatal(err)
	}
	pkgFile := filepath.Join(installDir, "resources", "app", "package.json")
	if err := os.WriteFile(pkgFile, []byte(`{"name":"legacy"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	stubPath := filepath.Join(append([]string{installDir}, LegacyInstallerScriptRelParts...)...)
	if err := os.WriteFile(stubPath, []byte("// large legacy installer script\n// line 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	SweepLegacyResourcesApp(installDir, nil, nil)

	if _, err := os.Lstat(nativeFile); !os.IsNotExist(err) {
		t.Fatalf("expected legacy native archive removed, err=%v", err)
	}
	if _, err := os.Lstat(pkgFile); !os.IsNotExist(err) {
		t.Fatalf("expected legacy package.json removed, err=%v", err)
	}
	gotStub, err := os.ReadFile(stubPath)
	if err != nil || string(gotStub) != LegacyInstallerStubContent {
		t.Fatalf("expected 1-line compat stub, got %q (err=%v)", string(gotStub), err)
	}

	// Symlinked resources/app/dist redirecting outside installDir must abort
	// cleanup completely without touching or writing anything outside.
	installDir2 := t.TempDir()
	outside := t.TempDir()
	outsideStub := filepath.Join(outside, "installer", "installer.js")
	if err := os.MkdirAll(filepath.Dir(outsideStub), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outsideStub, []byte("DO-NOT-OVERWRITE"), 0o644); err != nil {
		t.Fatal(err)
	}
	appDir2 := filepath.Join(installDir2, "resources", "app")
	if err := os.MkdirAll(appDir2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(appDir2, "dist")); err == nil {
		SweepLegacyResourcesApp(installDir2, nil, nil)
		gotOutside, readErr := os.ReadFile(outsideStub)
		if readErr != nil || string(gotOutside) != "DO-NOT-OVERWRITE" {
			t.Fatalf("SweepLegacyResourcesApp modified file outside installDir: got %q (err=%v)", string(gotOutside), readErr)
		}
	}

	// Symlinked installDir root itself redirecting outside must also abort with zero modifications.
	outsideRoot := t.TempDir()
	outsideRootNative := filepath.Join(outsideRoot, "resources", "app", "dist", "installer", "native", "postgres.tar.zst")
	if err := os.MkdirAll(filepath.Dir(outsideRootNative), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outsideRootNative, []byte("keep-native"), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideRootStub := filepath.Join(append([]string{outsideRoot}, LegacyInstallerScriptRelParts...)...)
	if err := os.WriteFile(outsideRootStub, []byte("DO-NOT-OVERWRITE-ROOT"), 0o644); err != nil {
		t.Fatal(err)
	}
	installLink := filepath.Join(t.TempDir(), "Linger")
	if err := os.Symlink(outsideRoot, installLink); err == nil {
		SweepLegacyResourcesApp(installLink, nil, nil)
		if _, err := os.Stat(outsideRootNative); err != nil {
			t.Fatalf("SweepLegacyResourcesApp deleted file through symlinked installDir root: %v", err)
		}
		gotRootStub, readErr := os.ReadFile(outsideRootStub)
		if readErr != nil || string(gotRootStub) != "DO-NOT-OVERWRITE-ROOT" {
			t.Fatalf("SweepLegacyResourcesApp overwrote stub through symlinked installDir root: got %q (err=%v)", string(gotRootStub), readErr)
		}
	}
}

func TestLegacyFlatRootCleanupAllowlist(t *testing.T) {
	shouldClean := []string{
		"locales",
		"swiftshader",
		"ffmpeg.dll",
		"d3dcompiler_47.dll",
		"resources.pak",
		"icudtl.dat",
		"v8_context_snapshot.bin",
		"LICENSES.chromium.html",
		"version",
		".Linger-legacy-exe-1700000000000",
	}
	for _, name := range shouldClean {
		if !IsLegacyFlatRootCleanupCandidate(name) {
			t.Errorf("expected %q to be a legacy flat cleanup candidate", name)
		}
	}

	mustPreserve := []string{
		"Linger.exe",
		"Uninstall Linger.exe",
		"current.json",
		"app-0.2.9",
		"resources",
	}
	for _, name := range mustPreserve {
		if IsLegacyFlatRootCleanupCandidate(name) {
			t.Errorf("must NOT clean %q", name)
		}
	}
}

func TestComputeStagedTreeSHA256DeterministicAndRejectsSymlinks(t *testing.T) {
	mkTree := func() string {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "resources", "computer"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "Linger.exe"), []byte("MZ-linger-payload"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "resources", "computer", "linger-computer-daemon.exe"), []byte("MZ-daemon-payload"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "resources", "a&b.txt"), []byte("amp"), 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	dirA := mkTree()
	dirB := mkTree()
	digestA, err := ComputeStagedTreeSHA256(dirA, nil, nil)
	if err != nil {
		t.Fatalf("ComputeStagedTreeSHA256(dirA) failed: %v", err)
	}
	digestB, err := ComputeStagedTreeSHA256(dirB, nil, nil)
	if err != nil {
		t.Fatalf("ComputeStagedTreeSHA256(dirB) failed: %v", err)
	}
	const wantCanonicalDigest = "85fd1bb2dd304c9129fbb9cf7eaa61f8bc7ce2b9fd001d5ea4d7fed6ebfefcce"
	if digestA != wantCanonicalDigest || digestB != wantCanonicalDigest {
		t.Fatalf("expected canonical digest %q, got (%q, %q)", wantCanonicalDigest, digestA, digestB)
	}

	if err := os.WriteFile(filepath.Join(dirA, "Linger.exe"), []byte("MZ-tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	tampered, err := ComputeStagedTreeSHA256(dirA, nil, nil)
	if err != nil {
		t.Fatalf("ComputeStagedTreeSHA256(tampered) failed: %v", err)
	}
	if tampered == digestB {
		t.Fatal("expected tampered file to change tree digest")
	}

	external := filepath.Join(t.TempDir(), "evil.exe")
	if err := os.WriteFile(external, []byte("evil"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(dirB, "linked.exe")); err == nil {
		if _, err := ComputeStagedTreeSHA256(dirB, nil, nil); err == nil {
			t.Fatal("expected symlink inside staged tree to be rejected")
		}
	}
}

func TestComputeStagedTreeSHA256ParallelEquivalenceAndOpenHooks(t *testing.T) {
	root := t.TempDir()
	for d := range 6 {
		sub := filepath.Join(root, fmt.Sprintf("dir-%02d", d))
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		for f := range 12 {
			body := fmt.Sprintf("payload-dir-%d-file-%d-%s", d, f, strings.Repeat("x", f*1024))
			if err := os.WriteFile(filepath.Join(sub, fmt.Sprintf("file-%02d.bin", f)), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	serialDigest, err := computeStagedTreeSHA256Workers(root, nil, nil, 1)
	if err != nil {
		t.Fatalf("serial tree hash failed: %v", err)
	}
	parallelDigest, err := computeStagedTreeSHA256Workers(root, nil, nil, 16)
	if err != nil {
		t.Fatalf("parallel tree hash failed: %v", err)
	}
	defaultDigest, err := ComputeStagedTreeSHA256(root, nil, nil)
	if err != nil {
		t.Fatalf("default tree hash failed: %v", err)
	}
	if serialDigest != parallelDigest || parallelDigest != defaultDigest {
		t.Fatalf("digest mismatch across worker counts: serial=%s parallel=%s default=%s", serialDigest, parallelDigest, defaultDigest)
	}

	dirSentinel := errors.New("dir reparse rejected")
	_, err = computeStagedTreeSHA256Workers(root, func(dirPath string) error {
		if strings.HasSuffix(dirPath, "dir-03") {
			return dirSentinel
		}
		return nil
	}, nil, 8)
	if !errors.Is(err, dirSentinel) {
		t.Fatalf("expected sentinel error from checkDir, got %v", err)
	}

	fileSentinel := errors.New("file reparse rejected")
	_, err = computeStagedTreeSHA256Workers(root, nil, func(filePath string) (*os.File, error) {
		if strings.HasSuffix(filePath, "file-07.bin") {
			return nil, fileSentinel
		}
		return os.Open(filePath)
	}, 8)
	if !errors.Is(err, fileSentinel) {
		t.Fatalf("expected sentinel error from openFile, got %v", err)
	}

	// Verify bounded read rejects a file whose size grew after stat.
	growingPath := filepath.Join(root, "dir-00", "file-00.bin")
	if _, err := hashFileSHA256ExactWithBuf(growingPath, 1, "dir-00/file-00.bin", make([]byte, 64), nil); err == nil {
		t.Fatal("expected size-change rejection when expectedSize is smaller than file size")
	}
}

func BenchmarkComputeStagedTreeSHA256(b *testing.B) {
	root := b.TempDir()
	for d := range 16 {
		sub := filepath.Join(root, fmt.Sprintf("pkg-%02d", d))
		if err := os.MkdirAll(sub, 0o755); err != nil {
			b.Fatal(err)
		}
		for f := range 64 {
			payload := make([]byte, 16*1024)
			payload[0] = byte(d)
			payload[1] = byte(f)
			if err := os.WriteFile(filepath.Join(sub, fmt.Sprintf("chunk-%02d.bin", f)), payload, 0o644); err != nil {
				b.Fatal(err)
			}
		}
	}
	b.Run("workers=1", func(b *testing.B) {
		for range b.N {
			if _, err := computeStagedTreeSHA256Workers(root, nil, nil, 1); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("workers=16", func(b *testing.B) {
		for range b.N {
			if _, err := computeStagedTreeSHA256Workers(root, nil, nil, 16); err != nil {
				b.Fatal(err)
			}
		}
	})
}
