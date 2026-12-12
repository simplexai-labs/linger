package localmodels

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type auditedOutboundRequest struct {
	Method   string
	Host     string
	Path     string
	RawQuery string
	Fragment string
	Headers  http.Header
	BodyLen  int
}

func newPrivacyAuditedTLSClient(ts *httptest.Server) *http.Client {
	routed := newRoutedTLSClient(ts)
	prod := newKitHTTPClient(nil)
	routed.Jar = prod.Jar
	routed.CheckRedirect = prod.CheckRedirect
	return routed
}

func TestKitUpdaterPrivacyZeroUploadAudit(t *testing.T) {
	// Verify default HTTP client sets no cookie jar and strips sensitive headers on redirects.
	prodClient := newKitHTTPClient(nil)
	if prodClient.Jar != nil {
		t.Fatal("expected nil CookieJar on kit HTTP client")
	}
	redirReq, err := http.NewRequest(http.MethodGet, "https://cdn.heylinger.com/cli/localmodels/0.2.1/pkg.tgz", nil)
	if err != nil {
		t.Fatal(err)
	}
	redirReq.Header.Set("Referer", "https://releases.heylinger.com/secret")
	redirReq.Header.Set("Cookie", "session=leak")
	redirReq.Header.Set("Authorization", "Bearer leak")
	redirReq.Header.Set("X-Forwarded-For", "192.168.1.50")
	redirReq.Header.Set("User-Agent", "Mozilla/5.0 custom")
	if err := prodClient.CheckRedirect(redirReq, []*http.Request{{}}); err != nil {
		t.Fatalf("CheckRedirect valid HTTPS: %v", err)
	}
	for _, forbidden := range []string{"Referer", "Cookie", "Authorization", "X-Forwarded-For"} {
		if got := redirReq.Header.Get(forbidden); got != "" {
			t.Fatalf("CheckRedirect failed to strip %s: got %q", forbidden, got)
		}
	}
	if got := redirReq.Header.Get("User-Agent"); got != kitHTTPUserAgent {
		t.Fatalf("CheckRedirect User-Agent = %q, want %q", got, kitHTTPUserAgent)
	}

	// End-to-end silent auto-update audit across manifest, signature, 302 redirect,
	// runtime tarball, and thin kit tarball.
	const secretComputerID = "comp-audit-never-send-998877"
	env := setupKitUpdaterTestEnv(t, "0.2.0")
	target := CurrentKitTarget()
	rt := buildRunnableV2RuntimeArchive(t, "3.12.16-r20260325.1a2b3c4d", fakeKitPythonConfig{})
	kit := buildRunnableV2ThinKitArchive(t, "0.2.1", strings.Repeat("a", 40), rt, fakeKitPythonConfig{})
	rawManifest, sig := signV2KitManifestForArchive(t, env.signer, KitChannelStable, 300, kit, func(doc map[string]any) {
		doc["releaseNotes"] = map[string][]string{"en": {"Zero-upload silent update audit"}}
		doc["releaseNotesUrl"] = "https://github.com/simplexai-labs/localmodels/releases/tag/v0.2.1"
	})

	var reqMu sync.Mutex
	var recorded []auditedOutboundRequest
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		reqMu.Lock()
		recorded = append(recorded, auditedOutboundRequest{
			Method:   r.Method,
			Host:     r.Host,
			Path:     r.URL.Path,
			RawQuery: r.URL.RawQuery,
			Fragment: r.URL.Fragment,
			Headers:  r.Header.Clone(),
			BodyLen:  len(body),
		})
		reqMu.Unlock()

		switch r.URL.Path {
		case "/cli/localmodels/channels/v4/stable/manifest.json":
			_, _ = w.Write(rawManifest)
		case "/cli/localmodels/channels/v4/stable/manifest.json.sig":
			_, _ = w.Write([]byte(sig))
		case "/cli/localmodels/python/" + rt.version + "/" + target + ".tgz":
			// Exercise redirect stripping too.
			w.Header().Set("Set-Cookie", "tracker=must-not-be-stored")
			http.Redirect(w, r, "https://cdn.heylinger.com/redirected/python/"+rt.version+"/"+target+".tgz", http.StatusFound)
		case "/redirected/python/" + rt.version + "/" + target + ".tgz":
			_, _ = w.Write(rt.archiveBytes)
		case "/cli/localmodels/" + kit.version + "/" + target + ".tgz":
			_, _ = w.Write(kit.archiveBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	updater := NewKitUpdater(KitUpdaterOptions{
		ToolHandle:         env.handle,
		BundledTool:        env.bundled,
		ToolsRoot:          env.toolsRoot,
		StateDirectory:     env.stateDir,
		BaseDirectory:      env.baseDir,
		ComputerID:         secretComputerID,
		LingerVersion:      "0.2.4",
		DaemonVersion:      "0.77.0",
		PublicKeys:         env.signer.publicKeys(),
		HTTPClient:         newPrivacyAuditedTLSClient(ts),
		DisableNpmFallback: true,
		DisableAutoCheck:   true,
	})
	defer updater.Close()

	updater.runBackgroundCycle(context.Background())

	st := updater.Status()
	if st.State != KitUpdateStateUpToDate || st.CurrentVersion != "0.2.1" || !st.AutoUpdated {
		t.Fatalf("expected silent auto-update to 0.2.1, got %+v", st)
	}

	reqMu.Lock()
	defer reqMu.Unlock()
	if len(recorded) < 5 {
		t.Fatalf("expected at least 5 audited requests (manifest, sig, redirect, runtime, kit), got %d", len(recorded))
	}
	for i, req := range recorded {
		if req.Method != http.MethodGet {
			t.Fatalf("req[%d] %s used non-GET method %q", i, req.Path, req.Method)
		}
		if req.BodyLen != 0 {
			t.Fatalf("req[%d] %s sent %d request body bytes", i, req.Path, req.BodyLen)
		}
		if req.RawQuery != "" || req.Fragment != "" {
			t.Fatalf("req[%d] %s carried query=%q fragment=%q", i, req.Path, req.RawQuery, req.Fragment)
		}
		if gotUA := req.Headers.Get("User-Agent"); gotUA != kitHTTPUserAgent {
			t.Fatalf("req[%d] %s User-Agent = %q, want %q", i, req.Path, gotUA, kitHTTPUserAgent)
		}
		for _, forbidden := range []string{"Cookie", "Authorization", "Referer", "X-Forwarded-For"} {
			if val := req.Headers.Get(forbidden); val != "" {
				t.Fatalf("req[%d] %s leaked forbidden header %s=%q", i, req.Path, forbidden, val)
			}
		}
		if strings.Contains(req.Host+req.Path, secretComputerID) {
			t.Fatalf("req[%d] leaked computerID in URL: %s%s", i, req.Host, req.Path)
		}
		for k, vals := range req.Headers {
			if strings.HasPrefix(strings.ToLower(k), "x-") {
				t.Fatalf("req[%d] %s sent unexpected X- header %s=%v", i, req.Path, k, vals)
			}
			for _, v := range vals {
				if strings.Contains(v, secretComputerID) {
					t.Fatalf("req[%d] %s leaked computerID in header %s=%q", i, req.Path, k, v)
				}
			}
		}
	}
}

func TestKitUpdaterSilentAutoUpdateStableThinKitOnly(t *testing.T) {
	t.Run("auto-applies stable v2 thin kit, survives restart hydration, and acknowledges on Dismiss", func(t *testing.T) {
		env := setupKitUpdaterTestEnv(t, "0.2.0")
		target := CurrentKitTarget()
		rt := buildRunnableV2RuntimeArchive(t, "3.12.16-r20260325.1a2b3c4d", fakeKitPythonConfig{})
		kit := buildRunnableV2ThinKitArchive(t, "0.2.1", strings.Repeat("b", 40), rt, fakeKitPythonConfig{})
		releaseURL := "https://github.com/simplexai-labs/localmodels/releases/tag/v0.2.1"
		rawManifest, sig := signV2KitManifestForArchive(t, env.signer, KitChannelStable, 310, kit, func(doc map[string]any) {
			doc["releaseNotes"] = map[string][]string{
				"en":    {"Faster local tool calls"},
				"zh-CN": {"\u66f4\u5feb\u7684\u672c\u5730\u5de5\u5177\u8c03\u7528"},
			}
			doc["releaseNotesUrl"] = releaseURL
		})

		ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/cli/localmodels/channels/v4/stable/manifest.json":
				_, _ = w.Write(rawManifest)
			case "/cli/localmodels/channels/v4/stable/manifest.json.sig":
				_, _ = w.Write([]byte(sig))
			case "/cli/localmodels/python/" + rt.version + "/" + target + ".tgz":
				_, _ = w.Write(rt.archiveBytes)
			case "/cli/localmodels/" + kit.version + "/" + target + ".tgz":
				_, _ = w.Write(kit.archiveBytes)
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()

		fixedNow := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
		updater := NewKitUpdater(KitUpdaterOptions{
			ToolHandle:         env.handle,
			BundledTool:        env.bundled,
			ToolsRoot:          env.toolsRoot,
			StateDirectory:     env.stateDir,
			BaseDirectory:      env.baseDir,
			ComputerID:         "comp-stable-v2",
			LingerVersion:      "0.2.4",
			DaemonVersion:      "0.77.0",
			PublicKeys:         env.signer.publicKeys(),
			HTTPClient:         newRoutedTLSClient(ts),
			DisableNpmFallback: true,
			DisableAutoCheck:   true,
			Now:                func() time.Time { return fixedNow },
		})
		defer updater.Close()

		genBefore := env.handle.Generation()
		updater.runBackgroundCycle(context.Background())

		if env.handle.Generation() != genBefore+1 {
			t.Fatalf("expected atomic ToolHandle swap without restart: before=%d after=%d", genBefore, env.handle.Generation())
		}
		st := updater.Status()
		if st.State != KitUpdateStateUpToDate ||
			st.CurrentVersion != "0.2.1" ||
			st.CurrentOrigin != KitOriginActive ||
			!st.AutoUpdated ||
			st.AutoUpdatedAt != "2026-12-12T09:00:00Z" ||
			st.PreviousVersion != "0.2.0" ||
			!st.RollbackAvailable ||
			st.ReleaseNotesURL != releaseURL ||
			len(st.ReleaseNotes["en"]) != 1 {
			t.Fatalf("unexpected auto-updated status: %+v", st)
		}

		// Simulate Daemon restart: fresh KitUpdater must hydrate AutoUpdated + RollbackAvailable.
		restarted := NewKitUpdater(KitUpdaterOptions{
			ToolHandle:         env.handle,
			BundledTool:        env.bundled,
			ToolsRoot:          env.toolsRoot,
			StateDirectory:     env.stateDir,
			BaseDirectory:      env.baseDir,
			ComputerID:         "comp-stable-v2",
			LingerVersion:      "0.2.4",
			DaemonVersion:      "0.77.0",
			PublicKeys:         env.signer.publicKeys(),
			HTTPClient:         newRoutedTLSClient(ts),
			DisableNpmFallback: true,
			DisableAutoCheck:   true,
		})
		defer restarted.Close()
		hyd := restarted.Status()
		if !hyd.AutoUpdated || hyd.PreviousVersion != "0.2.0" || !hyd.RollbackAvailable || hyd.ReleaseNotesURL != releaseURL {
			t.Fatalf("restart hydration lost auto-update metadata: %+v", hyd)
		}

		// Dismiss acknowledges the notice without revoking RollbackAvailable.
		dismissed := restarted.Dismiss()
		if dismissed.AutoUpdated || !dismissed.RollbackAvailable {
			t.Fatalf("expected Dismiss to clear AutoUpdated while preserving RollbackAvailable, got %+v", dismissed)
		}

		restartedAgain := NewKitUpdater(KitUpdaterOptions{
			ToolHandle:         env.handle,
			BundledTool:        env.bundled,
			ToolsRoot:          env.toolsRoot,
			StateDirectory:     env.stateDir,
			BaseDirectory:      env.baseDir,
			ComputerID:         "comp-stable-v2",
			LingerVersion:      "0.2.4",
			DaemonVersion:      "0.77.0",
			PublicKeys:         env.signer.publicKeys(),
			HTTPClient:         newRoutedTLSClient(ts),
			DisableNpmFallback: true,
			DisableAutoCheck:   true,
		})
		defer restartedAgain.Close()
		if restartedAgain.Status().AutoUpdated {
			t.Fatalf("expected acknowledged notice to stay dismissed across restart, got %+v", restartedAgain.Status())
		}
		if !restartedAgain.Status().RollbackAvailable {
			t.Fatalf("expected RollbackAvailable to persist after Dismiss, got %+v", restartedAgain.Status())
		}
	})

	t.Run("never auto-applies next/RC prerelease channels", func(t *testing.T) {
		env := setupKitUpdaterTestEnv(t, "0.2.0rc1")
		rt := buildRunnableV2RuntimeArchive(t, "3.12.16-r20260325.1a2b3c4d", fakeKitPythonConfig{})
		kit := buildRunnableV2ThinKitArchive(t, "0.2.0rc2", strings.Repeat("c", 40), rt, fakeKitPythonConfig{})
		rawManifest, sig := signV2KitManifestForArchive(t, env.signer, KitChannelNext, 320, kit, nil)

		var tarballHits atomic.Int32
		ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/cli/localmodels/channels/v4/next/manifest.json":
				_, _ = w.Write(rawManifest)
			case "/cli/localmodels/channels/v4/next/manifest.json.sig":
				_, _ = w.Write([]byte(sig))
			default:
				if strings.HasSuffix(r.URL.Path, ".tgz") {
					tarballHits.Add(1)
				}
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()

		updater := NewKitUpdater(KitUpdaterOptions{
			ToolHandle:         env.handle,
			BundledTool:        env.bundled,
			ToolsRoot:          env.toolsRoot,
			StateDirectory:     env.stateDir,
			BaseDirectory:      env.baseDir,
			ComputerID:         "comp-next-rc",
			LingerVersion:      "0.2.4",
			DaemonVersion:      "0.77.0",
			PublicKeys:         env.signer.publicKeys(),
			HTTPClient:         newRoutedTLSClient(ts),
			DisableNpmFallback: true,
			DisableAutoCheck:   true,
		})
		defer updater.Close()

		updater.runBackgroundCycle(context.Background())
		st := updater.Status()
		if st.State != KitUpdateStateAvailable || st.AutoUpdateSkipReason != KitAutoUpdateSkipNonStable {
			t.Fatalf("expected non_stable_channel skip on next RC, got %+v", st)
		}
		if tarballHits.Load() != 0 {
			t.Fatalf("expected 0 tarball hits for next channel, got %d", tarballHits.Load())
		}
	})

	t.Run("never auto-applies legacy monolithic v1 packages even on stable", func(t *testing.T) {
		env := setupKitUpdaterTestEnv(t, "0.2.0")
		v1Arch := buildRunnableKitArchive(t, "0.2.2", strings.Repeat("d", 40), fakeKitPythonConfig{})
		rawManifest, sig := signKitManifestForArchive(t, env.signer, KitChannelStable, 330, v1Arch, nil, nil)

		var tarballHits atomic.Int32
		ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/cli/localmodels/channels/v4/stable/manifest.json":
				_, _ = w.Write(rawManifest)
			case "/cli/localmodels/channels/v4/stable/manifest.json.sig":
				_, _ = w.Write([]byte(sig))
			default:
				if strings.HasSuffix(r.URL.Path, ".tgz") {
					tarballHits.Add(1)
				}
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()

		updater := NewKitUpdater(KitUpdaterOptions{
			ToolHandle:         env.handle,
			BundledTool:        env.bundled,
			ToolsRoot:          env.toolsRoot,
			StateDirectory:     env.stateDir,
			BaseDirectory:      env.baseDir,
			ComputerID:         "comp-v1-stable",
			LingerVersion:      "0.2.4",
			DaemonVersion:      "0.77.0",
			PublicKeys:         env.signer.publicKeys(),
			HTTPClient:         newRoutedTLSClient(ts),
			DisableNpmFallback: true,
			DisableAutoCheck:   true,
		})
		defer updater.Close()

		updater.runBackgroundCycle(context.Background())
		st := updater.Status()
		if st.State != KitUpdateStateAvailable || st.AutoUpdateSkipReason != KitAutoUpdateSkipNonThinKit {
			t.Fatalf("expected non_thin_kit skip on v1 package, got %+v", st)
		}
		if tarballHits.Load() != 0 {
			t.Fatalf("expected 0 tarball hits for v1 package, got %d", tarballHits.Load())
		}
	})
}

func TestKitUpdaterAutoUpdateControlsAndPrecedence(t *testing.T) {
	t.Run("user opt-out persists 0600, falls back to check-only, and manual Apply still works", func(t *testing.T) {
		env := setupKitUpdaterTestEnv(t, "0.2.0")
		target := CurrentKitTarget()
		rt := buildRunnableV2RuntimeArchive(t, "3.12.16-r20260325.1a2b3c4d", fakeKitPythonConfig{})
		kit := buildRunnableV2ThinKitArchive(t, "0.2.1", strings.Repeat("e", 40), rt, fakeKitPythonConfig{})
		rawManifest, sig := signV2KitManifestForArchive(t, env.signer, KitChannelStable, 340, kit, nil)

		var tarballHits atomic.Int32
		ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/cli/localmodels/channels/v4/stable/manifest.json":
				_, _ = w.Write(rawManifest)
			case "/cli/localmodels/channels/v4/stable/manifest.json.sig":
				_, _ = w.Write([]byte(sig))
			case "/cli/localmodels/python/" + rt.version + "/" + target + ".tgz":
				tarballHits.Add(1)
				_, _ = w.Write(rt.archiveBytes)
			case "/cli/localmodels/" + kit.version + "/" + target + ".tgz":
				tarballHits.Add(1)
				_, _ = w.Write(kit.archiveBytes)
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()

		updater := NewKitUpdater(KitUpdaterOptions{
			ToolHandle:         env.handle,
			BundledTool:        env.bundled,
			ToolsRoot:          env.toolsRoot,
			StateDirectory:     env.stateDir,
			BaseDirectory:      env.baseDir,
			ComputerID:         "comp-opt-out",
			LingerVersion:      "0.2.4",
			DaemonVersion:      "0.77.0",
			PublicKeys:         env.signer.publicKeys(),
			HTTPClient:         newRoutedTLSClient(ts),
			DisableNpmFallback: true,
			DisableAutoCheck:   true,
		})
		defer updater.Close()

		if !updater.Status().AutoUpdateEnabled || updater.Status().AutoUpdateEnvForced {
			t.Fatalf("expected default auto-update enabled and not env-forced, got %+v", updater.Status())
		}

		updated, err := updater.SetAutoUpdateEnabled(false)
		if err != nil || updated.AutoUpdateEnabled {
			t.Fatalf("SetAutoUpdateEnabled(false): st=%+v err=%v", updated, err)
		}
		if runtime.GOOS != "windows" {
			info, statErr := os.Stat(AutoUpdatePrefsFilePath(env.toolsRoot))
			if statErr != nil {
				t.Fatalf("stat auto-update.json: %v", statErr)
			}
			if perm := info.Mode().Perm(); perm != 0o600 {
				t.Fatalf("auto-update.json mode = %o, want 0600", perm)
			}
		}

		updater.runBackgroundCycle(context.Background())
		st := updater.Status()
		if st.State != KitUpdateStateAvailable || st.AutoUpdateSkipReason != KitAutoUpdateSkipDisabled {
			t.Fatalf("expected check-only available + disabled skip reason, got %+v", st)
		}
		if tarballHits.Load() != 0 {
			t.Fatalf("expected 0 tarball hits when disabled, got %d", tarballHits.Load())
		}

		// Manual Apply still works and marks AutoUpdated=false.
		applied, err := updater.Apply(context.Background(), KitApplyOptions{})
		if err != nil || applied.State != KitUpdateStateUpToDate || applied.CurrentVersion != "0.2.1" || applied.AutoUpdated {
			t.Fatalf("manual Apply when auto-update disabled failed: st=%+v err=%v", applied, err)
		}
	})

	t.Run("env var LINGER_LOCALMODELS_KIT_AUTO_UPDATE=0 forces off and locks toggle", func(t *testing.T) {
		env := setupKitUpdaterTestEnv(t, "0.2.0")
		rt := buildRunnableV2RuntimeArchive(t, "3.12.16-r20260325.1a2b3c4d", fakeKitPythonConfig{})
		kit := buildRunnableV2ThinKitArchive(t, "0.2.1", strings.Repeat("f", 40), rt, fakeKitPythonConfig{})
		rawManifest, sig := signV2KitManifestForArchive(t, env.signer, KitChannelStable, 345, kit, nil)

		var tarballHits atomic.Int32
		ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/cli/localmodels/channels/v4/stable/manifest.json":
				_, _ = w.Write(rawManifest)
			case "/cli/localmodels/channels/v4/stable/manifest.json.sig":
				_, _ = w.Write([]byte(sig))
			default:
				if strings.HasSuffix(r.URL.Path, ".tgz") {
					tarballHits.Add(1)
				}
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()

		enabled, forced := ParseKitAutoUpdateEnv(map[string]string{KitAutoUpdateEnvVar: "0"})
		if enabled || !forced {
			t.Fatalf("ParseKitAutoUpdateEnv(0) = (%v, %v), want (false, true)", enabled, forced)
		}
		envOverride := enabled

		updater := NewKitUpdater(KitUpdaterOptions{
			ToolHandle:            env.handle,
			BundledTool:           env.bundled,
			ToolsRoot:             env.toolsRoot,
			StateDirectory:        env.stateDir,
			BaseDirectory:         env.baseDir,
			ComputerID:            "comp-env-off",
			LingerVersion:         "0.2.4",
			DaemonVersion:         "0.77.0",
			PublicKeys:            env.signer.publicKeys(),
			HTTPClient:            newRoutedTLSClient(ts),
			DisableNpmFallback:    true,
			DisableAutoCheck:      true,
			AutoUpdateEnvOverride: &envOverride,
		})
		defer updater.Close()

		if updater.Status().AutoUpdateEnabled || !updater.Status().AutoUpdateEnvForced {
			t.Fatalf("expected env-forced disabled, got %+v", updater.Status())
		}
		if _, err := updater.SetAutoUpdateEnabled(true); !errors.Is(err, ErrKitAutoUpdateEnvForced) {
			t.Fatalf("expected ErrKitAutoUpdateEnvForced, got %v", err)
		}

		updater.runBackgroundCycle(context.Background())
		st := updater.Status()
		if st.State != KitUpdateStateAvailable || st.AutoUpdateSkipReason != KitAutoUpdateSkipEnvDisabled {
			t.Fatalf("expected env_disabled skip, got %+v", st)
		}
		if tarballHits.Load() != 0 {
			t.Fatalf("expected 0 tarball hits when env disabled, got %d", tarballHits.Load())
		}
	})

	t.Run("dev override LINGER_LOCALMODELS_DEV_PYTHON disables updater completely", func(t *testing.T) {
		env := setupKitUpdaterTestEnv(t, "0.2.0")
		updater := NewKitUpdater(KitUpdaterOptions{
			ToolHandle:       env.handle,
			BundledTool:      env.bundled,
			ToolsRoot:        env.toolsRoot,
			StateDirectory:   env.stateDir,
			BaseDirectory:    env.baseDir,
			Environment:      map[string]string{"LINGER_LOCALMODELS_DEV_PYTHON": "/usr/bin/python3"},
			DisableAutoCheck: true,
		})
		defer updater.Close()
		st := updater.Status()
		if st.State != KitUpdateStateDisabled || st.AutoUpdateEnabled {
			t.Fatalf("expected disabled updater under dev override, got %+v", st)
		}
		if _, err := updater.SetAutoUpdateEnabled(true); !errors.Is(err, ErrKitUpdateDisabled) {
			t.Fatalf("expected ErrKitUpdateDisabled under dev override, got %v", err)
		}
	})
}

func TestKitUpdaterSilentAutoUpdateWaitsForActiveJobsWithoutDisruption(t *testing.T) {
	env := setupKitUpdaterTestEnv(t, "0.2.0")
	lib := New(Options{ToolHandle: env.handle, JobDirectory: filepath.Join(t.TempDir(), "jobs")})
	defer lib.Close()
	runtimeIndex := []byte(`{"schema":"localmodels.runtime-index/v1","models":[{"id":"qwen3-4b:Q4_K_M","state":"loaded","pool":"system","engine":"llama.cpp","base_url":"http://127.0.0.1:18080/v1","health_url":"http://127.0.0.1:18080/health"}]}`)
	if err := os.WriteFile(filepath.Join(env.stateDir, runtimeIndexFilename), runtimeIndex, 0o600); err != nil {
		t.Fatal(err)
	}
	lib.mu.Lock()
	lib.activity["qwen3-4b:Q4_K_M"] = &modelActivity{activeLeases: 1, lastUsedAt: time.Now()}
	lib.healthURLs["qwen3-4b:Q4_K_M"] = cachedHealthEndpoint{baseURL: "http://127.0.0.1:18080/v1", healthURL: "http://127.0.0.1:18080/health"}
	lib.jobs["qwen3-8b:Q4_K_M"] = &job{action: Action{Name: ActionDownload, Model: "qwen3-8b:Q4_K_M"}}
	lib.mu.Unlock()

	target := CurrentKitTarget()
	rt := buildRunnableV2RuntimeArchive(t, "3.12.16-r20260325.1a2b3c4d", fakeKitPythonConfig{})
	kit := buildRunnableV2ThinKitArchive(t, "0.2.1", strings.Repeat("1", 40), rt, fakeKitPythonConfig{})
	rawManifest, sig := signV2KitManifestForArchive(t, env.signer, KitChannelStable, 350, kit, nil)

	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cli/localmodels/channels/v4/stable/manifest.json":
			_, _ = w.Write(rawManifest)
		case "/cli/localmodels/channels/v4/stable/manifest.json.sig":
			_, _ = w.Write([]byte(sig))
		case "/cli/localmodels/python/" + rt.version + "/" + target + ".tgz":
			_, _ = w.Write(rt.archiveBytes)
		case "/cli/localmodels/" + kit.version + "/" + target + ".tgz":
			_, _ = w.Write(kit.archiveBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	updater := NewKitUpdater(KitUpdaterOptions{
		ToolHandle:         env.handle,
		BundledTool:        env.bundled,
		ToolsRoot:          env.toolsRoot,
		StateDirectory:     env.stateDir,
		BaseDirectory:      env.baseDir,
		Library:            lib,
		ComputerID:         "comp-wait-jobs",
		LingerVersion:      "0.2.4",
		DaemonVersion:      "0.77.0",
		PublicKeys:         env.signer.publicKeys(),
		HTTPClient:         newRoutedTLSClient(ts),
		DisableNpmFallback: true,
		DisableAutoCheck:   true,
		JobPollInterval:    20 * time.Millisecond,
		JobWaitTimeout:     5 * time.Second,
	})
	defer updater.Close()

	waitingCh := make(chan struct{}, 1)
	updater.OnStatus(func(st KitUpdateStatus) {
		if st.State == KitUpdateStateWaitingForJobs {
			select {
			case waitingCh <- struct{}{}:
			default:
			}
		}
	})

	done := make(chan struct{})
	go func() {
		defer close(done)
		updater.runBackgroundCycle(context.Background())
	}()

	select {
	case <-waitingCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for waiting_for_jobs during silent auto-update")
	}

	if env.handle.Generation() != 1 {
		t.Fatalf("ToolHandle swapped while CLI download job was still active (gen=%d)", env.handle.Generation())
	}

	// Drain CLI job while keeping active inference lease untouched.
	lib.mu.Lock()
	delete(lib.jobs, "qwen3-8b:Q4_K_M")
	lib.mu.Unlock()

	<-done
	st := updater.Status()
	if st.State != KitUpdateStateUpToDate || st.CurrentVersion != "0.2.1" || !st.AutoUpdated {
		t.Fatalf("expected silent auto-update to complete after job drain, got %+v", st)
	}
	if env.handle.Generation() != 2 {
		t.Fatalf("expected ToolHandle generation 2, got %d", env.handle.Generation())
	}

	lib.mu.Lock()
	act := lib.activity["qwen3-4b:Q4_K_M"]
	health := lib.healthURLs["qwen3-4b:Q4_K_M"]
	lib.mu.Unlock()
	if act == nil || act.activeLeases != 1 || health.healthURL != "http://127.0.0.1:18080/health" {
		t.Fatalf("active inference session disturbed by silent auto-update: act=%+v health=%+v", act, health)
	}
}

func TestKitUpdaterAutoUpdateAntiLoopBackoffAndSuppression(t *testing.T) {
	t.Run("transient download failures back off exponentially then suppress without looping", func(t *testing.T) {
		env := setupKitUpdaterTestEnv(t, "0.2.0")
		target := CurrentKitTarget()
		rt := buildRunnableV2RuntimeArchive(t, "3.12.16-r20260325.1a2b3c4d", fakeKitPythonConfig{})
		kit := buildRunnableV2ThinKitArchive(t, "0.2.1", strings.Repeat("2", 40), rt, fakeKitPythonConfig{})
		rawManifest, sig := signV2KitManifestForArchive(t, env.signer, KitChannelStable, 360, kit, nil)

		var tarballHits atomic.Int32
		ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/cli/localmodels/channels/v4/stable/manifest.json":
				_, _ = w.Write(rawManifest)
			case "/cli/localmodels/channels/v4/stable/manifest.json.sig":
				_, _ = w.Write([]byte(sig))
			case "/cli/localmodels/python/" + rt.version + "/" + target + ".tgz",
				"/cli/localmodels/" + kit.version + "/" + target + ".tgz":
				tarballHits.Add(1)
				http.Error(w, "service unavailable", http.StatusServiceUnavailable)
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()

		var clockMu sync.Mutex
		now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
		advance := func(d time.Duration) {
			clockMu.Lock()
			now = now.Add(d)
			clockMu.Unlock()
		}

		updater := NewKitUpdater(KitUpdaterOptions{
			ToolHandle:            env.handle,
			BundledTool:           env.bundled,
			ToolsRoot:             env.toolsRoot,
			StateDirectory:        env.stateDir,
			BaseDirectory:         env.baseDir,
			ComputerID:            "comp-backoff",
			LingerVersion:         "0.2.4",
			DaemonVersion:         "0.77.0",
			PublicKeys:            env.signer.publicKeys(),
			HTTPClient:            newRoutedTLSClient(ts),
			DisableNpmFallback:    true,
			DisableAutoCheck:      true,
			AutoUpdateRetryBase:   15 * time.Minute,
			AutoUpdateMaxAttempts: 3,
			Now: func() time.Time {
				clockMu.Lock()
				defer clockMu.Unlock()
				return now
			},
		})
		defer updater.Close()

		// Attempt 1 fails -> enters 15m retry backoff.
		updater.runBackgroundCycle(context.Background())
		if st := updater.Status(); st.AutoUpdateSkipReason != KitAutoUpdateSkipRetryBackoff {
			t.Fatalf("attempt 1 skip reason = %q, want %q (status=%+v)", st.AutoUpdateSkipReason, KitAutoUpdateSkipRetryBackoff, st)
		}
		hitsAfter1 := tarballHits.Load()
		if hitsAfter1 == 0 {
			t.Fatal("expected attempt 1 to attempt tarball download")
		}

		// Polling 5m later must skip without touching tarballs.
		advance(5 * time.Minute)
		updater.runBackgroundCycle(context.Background())
		if tarballHits.Load() != hitsAfter1 {
			t.Fatalf("expected 0 tarball hits during 15m backoff window, got delta=%d", tarballHits.Load()-hitsAfter1)
		}

		// Advance past 15m -> attempt 2 fails -> enters 1h retry backoff.
		advance(11 * time.Minute)
		updater.runBackgroundCycle(context.Background())
		hitsAfter2 := tarballHits.Load()
		if hitsAfter2 <= hitsAfter1 {
			t.Fatal("expected attempt 2 to retry after 15m backoff expired")
		}
		if st := updater.Status(); st.AutoUpdateSkipReason != KitAutoUpdateSkipRetryBackoff {
			t.Fatalf("attempt 2 skip reason = %q, want %q", st.AutoUpdateSkipReason, KitAutoUpdateSkipRetryBackoff)
		}

		// Polling 30m later must still be inside 1h backoff window.
		advance(30 * time.Minute)
		updater.runBackgroundCycle(context.Background())
		if tarballHits.Load() != hitsAfter2 {
			t.Fatalf("expected 0 tarball hits during 1h backoff window, got delta=%d", tarballHits.Load()-hitsAfter2)
		}

		// Advance past 1h -> attempt 3 fails -> permanently suppressed for this version+sha256.
		advance(35 * time.Minute)
		updater.runBackgroundCycle(context.Background())
		hitsAfter3 := tarballHits.Load()
		if hitsAfter3 <= hitsAfter2 {
			t.Fatal("expected attempt 3 to retry after 1h backoff expired")
		}
		if st := updater.Status(); st.AutoUpdateSkipReason != KitAutoUpdateSkipFailureSuppressed {
			t.Fatalf("attempt 3 skip reason = %q, want %q", st.AutoUpdateSkipReason, KitAutoUpdateSkipFailureSuppressed)
		}

		// Even 24h later, suppressed version never retries automatically.
		advance(24 * time.Hour)
		updater.runBackgroundCycle(context.Background())
		if tarballHits.Load() != hitsAfter3 {
			t.Fatalf("expected 0 tarball hits after failure suppression, got delta=%d", tarballHits.Load()-hitsAfter3)
		}
	})

	t.Run("smoke test failure suppresses immediately and records rejected.json", func(t *testing.T) {
		env := setupKitUpdaterTestEnv(t, "0.2.0")
		target := CurrentKitTarget()
		rt := buildRunnableV2RuntimeArchive(t, "3.12.16-r20260325.1a2b3c4d", fakeKitPythonConfig{})
		badKit := buildRunnableV2ThinKitArchive(t, "0.2.1", strings.Repeat("3", 40), rt, fakeKitPythonConfig{
			CapabilitiesJSON: `{"schema":"localmodels.capabilities/v1","compatibility":{"cliContract":"99.0"}}`,
		})
		rawManifest, sig := signV2KitManifestForArchive(t, env.signer, KitChannelStable, 370, badKit, nil)

		var kitHits atomic.Int32
		ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/cli/localmodels/channels/v4/stable/manifest.json":
				_, _ = w.Write(rawManifest)
			case "/cli/localmodels/channels/v4/stable/manifest.json.sig":
				_, _ = w.Write([]byte(sig))
			case "/cli/localmodels/python/" + rt.version + "/" + target + ".tgz":
				_, _ = w.Write(rt.archiveBytes)
			case "/cli/localmodels/" + badKit.version + "/" + target + ".tgz":
				kitHits.Add(1)
				_, _ = w.Write(badKit.archiveBytes)
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()

		updater := NewKitUpdater(KitUpdaterOptions{
			ToolHandle:         env.handle,
			BundledTool:        env.bundled,
			ToolsRoot:          env.toolsRoot,
			StateDirectory:     env.stateDir,
			BaseDirectory:      env.baseDir,
			ComputerID:         "comp-smoke-fail",
			LingerVersion:      "0.2.4",
			DaemonVersion:      "0.77.0",
			PublicKeys:         env.signer.publicKeys(),
			HTTPClient:         newRoutedTLSClient(ts),
			DisableNpmFallback: true,
			DisableAutoCheck:   true,
		})
		defer updater.Close()

		updater.runBackgroundCycle(context.Background())
		st := updater.Status()
		if st.State != KitUpdateStateFailed || st.AutoUpdateSkipReason != KitAutoUpdateSkipFailureSuppressed {
			t.Fatalf("expected immediate failure_suppressed on smoke failure, got %+v", st)
		}
		if !IsKitRejected(env.toolsRoot, badKit.version, badKit.sha256) {
			t.Fatal("expected smoke-failed version recorded in rejected.json")
		}
		hitsAfter1 := kitHits.Load()

		// Subsequent background cycle must not re-download the rejected build.
		updater.runBackgroundCycle(context.Background())
		if kitHits.Load() != hitsAfter1 {
			t.Fatalf("expected 0 kit downloads on subsequent cycle after smoke rejection, got delta=%d", kitHits.Load()-hitsAfter1)
		}
	})

	t.Run("manual rollback clears AutoUpdated and prevents re-installing rolled-back version", func(t *testing.T) {
		env := setupKitUpdaterTestEnv(t, "0.2.0")
		target := CurrentKitTarget()
		rt := buildRunnableV2RuntimeArchive(t, "3.12.16-r20260325.1a2b3c4d", fakeKitPythonConfig{})
		kit := buildRunnableV2ThinKitArchive(t, "0.2.1", strings.Repeat("4", 40), rt, fakeKitPythonConfig{})
		rawManifest, sig := signV2KitManifestForArchive(t, env.signer, KitChannelStable, 380, kit, nil)

		var kitHits atomic.Int32
		ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/cli/localmodels/channels/v4/stable/manifest.json":
				_, _ = w.Write(rawManifest)
			case "/cli/localmodels/channels/v4/stable/manifest.json.sig":
				_, _ = w.Write([]byte(sig))
			case "/cli/localmodels/python/" + rt.version + "/" + target + ".tgz":
				_, _ = w.Write(rt.archiveBytes)
			case "/cli/localmodels/" + kit.version + "/" + target + ".tgz":
				kitHits.Add(1)
				_, _ = w.Write(kit.archiveBytes)
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()

		updater := NewKitUpdater(KitUpdaterOptions{
			ToolHandle:         env.handle,
			BundledTool:        env.bundled,
			ToolsRoot:          env.toolsRoot,
			StateDirectory:     env.stateDir,
			BaseDirectory:      env.baseDir,
			ComputerID:         "comp-rollback",
			LingerVersion:      "0.2.4",
			DaemonVersion:      "0.77.0",
			PublicKeys:         env.signer.publicKeys(),
			HTTPClient:         newRoutedTLSClient(ts),
			DisableNpmFallback: true,
			DisableAutoCheck:   true,
		})
		defer updater.Close()

		updater.runBackgroundCycle(context.Background())
		if st := updater.Status(); !st.AutoUpdated || !st.RollbackAvailable || st.CurrentVersion != "0.2.1" {
			t.Fatalf("expected auto-update to 0.2.1, got %+v", st)
		}

		rolled, err := updater.Rollback(context.Background())
		if err != nil || rolled.State != KitUpdateStateRolledBack || rolled.CurrentVersion != "0.2.0" || rolled.AutoUpdated || rolled.RollbackAvailable {
			t.Fatalf("unexpected rollback status: st=%+v err=%v", rolled, err)
		}
		if !IsKitRejected(env.toolsRoot, kit.version, kit.sha256) {
			t.Fatal("expected rolled-back version recorded in rejected.json")
		}

		hitsBeforeRecheck := kitHits.Load()
		updater.runBackgroundCycle(context.Background())
		if kitHits.Load() != hitsBeforeRecheck {
			t.Fatalf("expected rolled-back version never re-downloaded automatically, got delta=%d", kitHits.Load()-hitsBeforeRecheck)
		}
		if cur := updater.Status().CurrentVersion; cur != "0.2.0" {
			t.Fatalf("expected current version to remain 0.2.0 after recheck, got %q", cur)
		}
	})
}

func TestKitManifestReleaseNotesURLValidation(t *testing.T) {
	signer := newTestKitSigner(t, "test-release-notes-key", 0x55)
	rt := buildRunnableV2RuntimeArchive(t, "3.12.16-r20260325.1a2b3c4d", fakeKitPythonConfig{})
	kit := buildRunnableV2ThinKitArchive(t, "0.2.1", strings.Repeat("5", 40), rt, fakeKitPythonConfig{})
	opts := VerifyKitManifestOptions{
		PublicKeys: signer.publicKeys(),
		Target:     CurrentKitTarget(),
	}

	validURL := "https://github.com/simplexai-labs/localmodels/releases/tag/v0.2.1"
	raw, sig := signV2KitManifestForArchive(t, signer, KitChannelStable, 400, kit, func(doc map[string]any) {
		doc["releaseNotesUrl"] = validURL
	})
	manifest, _, err := VerifyAndValidateKitManifest(raw, sig, opts)
	if err != nil {
		t.Fatalf("expected valid releaseNotesUrl accepted, got %v", err)
	}
	if manifest.ReleaseNotesURL != validURL {
		t.Fatalf("ReleaseNotesURL = %q, want %q", manifest.ReleaseNotesURL, validURL)
	}

	invalidURLs := []string{
		"http://github.com/simplexai-labs/localmodels/releases/tag/v0.2.1",
		"https://github.com/simplexai-labs/localmodels/releases?tracking=1",
		"https://github.com/simplexai-labs/localmodels/releases#anchor",
		"https://user:pass@github.com/simplexai-labs/localmodels/releases",
		"https://127.0.0.1/releases",
		"https://github.com/" + strings.Repeat("a", 505),
	}
	for _, bad := range invalidURLs {
		rawBad, sigBad := signV2KitManifestForArchive(t, signer, KitChannelStable, 401, kit, func(doc map[string]any) {
			doc["releaseNotesUrl"] = bad
		})
		if _, _, err := VerifyAndValidateKitManifest(rawBad, sigBad, opts); err == nil {
			t.Fatalf("expected invalid releaseNotesUrl %q rejected", bad)
		}
	}
}
