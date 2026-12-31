package computercli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/localtools"
)

func TestDoctorBrowserCheckLinuxChromeProfiles(t *testing.T) {
	home := t.TempDir()
	chrome := filepath.Join(home, "google-chrome-stable")
	if err := os.WriteFile(chrome, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	data := localtools.ChromeUserDataDirectory("linux", []string{"HOME=" + home, "XDG_CONFIG_HOME=relative"})
	check := inspectBrowserCandidates("linux", data, []string{chrome}, nil)
	if check.Status != "pass" || !strings.Contains(check.Detail, "No Linger or Playwright extension") || !strings.Contains(check.Detail, "Connect my browser") {
		t.Fatalf("Chrome without an extension: %+v", check)
	}
	extension := filepath.Join(home, ".config", "google-chrome", "Profile 1", "Extensions", localtools.LingerStoreExtensionID)
	if err := os.MkdirAll(extension, 0o700); err != nil {
		t.Fatal(err)
	}
	check = inspectBrowserCandidates("linux", data, []string{chrome}, nil)
	if check.Status != "pass" || !strings.Contains(check.Detail, "Linger Browser Bridge") || !strings.Contains(check.Detail, "Profile 1") {
		t.Fatalf("Chrome with extension: %+v", check)
	}
}

func TestDoctorBrowserCheckLinuxFallbacks(t *testing.T) {
	home := t.TempDir()
	chromium := filepath.Join(home, "chromium")
	chrome := filepath.Join(home, "google-chrome")
	candidates := []string{chromium, chrome}
	if check := inspectBrowserCandidates("linux", home, candidates, nil); check.Status != "warn" || !strings.Contains(check.Detail, "Chromium") {
		t.Fatalf("no browser: %+v", check)
	}
	if err := os.WriteFile(chromium, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if check := inspectBrowserCandidates("linux", home, candidates, nil); check.Status != "warn" {
			t.Fatalf("non-executable Chromium: %+v", check)
		}
	}
	if err := os.Chmod(chromium, 0o700); err != nil {
		t.Fatal(err)
	}
	if check := inspectBrowserCandidates("linux", home, candidates, nil); check.Status != "pass" || !strings.Contains(check.Detail, "isolated Chromium") {
		t.Fatalf("Chromium only: %+v", check)
	}
	// A system Chromium can precede a Google Chrome installation on PATH.
	if err := os.WriteFile(chrome, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	if check := inspectBrowserCandidates("linux", home, candidates, nil); check.Status != "pass" || !strings.Contains(check.Detail, "Connect my browser") {
		t.Fatalf("Chromium and Chrome: %+v", check)
	}
}

// Without Chrome, doctor reports the browser tools working in Edge, and
// warns only when neither browser is installed.
func TestDoctorBrowserCheckAcceptsEdgeWithoutChrome(t *testing.T) {
	root := t.TempDir()
	environment := map[string]string{"ProgramFiles": root}
	if check := inspectBrowserMode(t.TempDir(), environment, "windows"); check.Status != "warn" {
		t.Fatalf("no browser: %+v", check)
	}
	edge := filepath.Join(root, "Microsoft", "Edge", "Application", "msedge.exe")
	if err := os.MkdirAll(filepath.Dir(edge), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(edge, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	if check := inspectBrowserMode(t.TempDir(), environment, "windows"); check.Status != "pass" || !strings.Contains(check.Detail, "Microsoft Edge") {
		t.Fatalf("Edge only: %+v", check)
	}
}

func TestDoctorBrowserCheckDetectsUnpackedLingerExtension(t *testing.T) {
	home := t.TempDir()
	chrome := filepath.Join(home, "Applications", "Google Chrome.app", "Contents", "MacOS", "Google Chrome")
	if err := os.MkdirAll(filepath.Dir(chrome), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(chrome, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	profileDir := filepath.Join(home, "Library", "Application Support", "Google", "Chrome", "Default")
	if err := os.MkdirAll(profileDir, 0o700); err != nil {
		t.Fatal(err)
	}
	prefs := `{"extensions":{"settings":{"dlcekmdooeiimphejbclfcgfcgdamaee":{"location":4,"state":1,"path":"/tmp/dist"}}}}`
	if err := os.WriteFile(filepath.Join(profileDir, "Preferences"), []byte(prefs), 0o600); err != nil {
		t.Fatal(err)
	}
	check := inspectBrowserMode(home, map[string]string{"HOME": home}, "darwin")
	if check.Status != "pass" || !strings.Contains(check.Detail, "Linger Browser Bridge") || !strings.Contains(check.Detail, "Default") {
		t.Fatalf("unpacked Linger extension check = %+v", check)
	}
}

func TestDoctorBrowserCheckDetectsStoreLingerExtension(t *testing.T) {
	home := t.TempDir()
	chrome := filepath.Join(home, "Applications", "Google Chrome.app", "Contents", "MacOS", "Google Chrome")
	if err := os.MkdirAll(filepath.Dir(chrome), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(chrome, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	storeDir := filepath.Join(home, "Library", "Application Support", "Google", "Chrome", "Profile 1", "Extensions", "iimfdanpgnpccnaobfpiiofkegjeckjh")
	if err := os.MkdirAll(storeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	check := inspectBrowserMode(home, map[string]string{"HOME": home}, "darwin")
	if check.Status != "pass" || !strings.Contains(check.Detail, "Linger Browser Bridge") || !strings.Contains(check.Detail, "Profile 1") {
		t.Fatalf("store Linger extension check = %+v", check)
	}
}

func TestDoctorBrowserCheckWindowsLocalAppData(t *testing.T) {
	root := t.TempDir()
	chrome := filepath.Join(root, "Google", "Chrome")
	if err := os.MkdirAll(filepath.Join(chrome, "Application"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(chrome, "Application", "chrome.exe"), nil, 0o700); err != nil {
		t.Fatal(err)
	}
	extension := filepath.Join(chrome, "User Data", "Default", "Extensions", localtools.LingerStoreExtensionID)
	if err := os.MkdirAll(extension, 0o700); err != nil {
		t.Fatal(err)
	}
	check := inspectBrowserMode(t.TempDir(), map[string]string{"LocalAppData": root}, "windows")
	if check.Status != "pass" || !strings.Contains(check.Detail, "Linger Browser Bridge") {
		t.Fatalf("Windows Chrome in LocalAppData: %+v", check)
	}
}
