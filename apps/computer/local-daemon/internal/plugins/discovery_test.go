package plugins

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestRuntimeProbeGraceAndDeferredStartup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	home := t.TempDir()
	env := map[string]string{"PATH": home + ":/usr/bin:/bin", "HOME": home}
	opts := Options{StateDirectory: home, PluginsDirectory: t.TempDir(), TempBase: home, Environment: func() map[string]string { return env }, ProbeTimeout: 500 * time.Millisecond}
	script := `#!/bin/sh
if [ "$1" = "--version" ]; then echo "2.0"; exit 0; fi
if [ -f "$HOME/slow" ]; then touch "$HOME/ran"; exit 1; fi
while IFS= read -r line; do
 case "$line" in
 *'"initialize"'*) echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{}}}';;
 *'"session/new"'*) echo '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"q","configOptions":[{"id":"model","currentValue":"fast","options":[{"value":"fast","name":"Fast"}]}]}}';;
 esac
done
`
	if err := os.WriteFile(filepath.Join(home, "demo-acp"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	writePublicationFile(t, filepath.Join(opts.PluginsDirectory, "demo.json"), `{"id":"demo","name":"Demo","command":"demo-acp","args":["--acp"]}`)
	m := NewManager(opts)
	defer m.Close()
	if _, err := m.Configure(t.Context(), ConfigureInput{PluginID: LocalPolicyPluginID, AllowUnverified: new(true)}); err != nil {
		t.Fatal(err)
	}
	enablePackage(t, m, "demo")
	exec, ok := m.ResolveModelExecution("demo/fast", env)
	if !ok {
		t.Fatal("no execution")
	}
	if err := os.WriteFile(filepath.Join(home, "slow"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	n := NewManager(opts)
	defer n.Close()
	if s := n.StartupSnapshot(t.Context()); s.PluginInventory != nil || s.Status == "ready" {
		t.Fatal("advertised unverified runtime")
	}
	if _, err := os.Stat(filepath.Join(home, "ran")); !os.IsNotExist(err) {
		t.Fatal("runtime launched before control startup")
	}
	if s := n.MonitorSnapshot(t.Context()); s.PluginInventory == nil || s.Status == "ready" {
		t.Fatal("monitor fabricated a successful probe")
	}
	age := func(elapsed time.Duration) {
		for key, r := range m.probes.runtimes {
			r.checkedAt = time.Now().Add(-elapsed)
			m.probes.runtimes[key] = r
		}
		m.lastScan = time.Time{}
		m.MonitorSnapshot(t.Context())
	}
	age(probeFreshness)
	if _, ready := m.ResolveModelExecution("demo/fast", env); !ready || !exec.CheckPluginGrant(false) {
		t.Fatal("one failed check removed an unchanged runtime")
	}
	age(probeRetention)
	if _, ready := m.ResolveModelExecution("demo/fast", env); ready {
		t.Fatal("retained a stale catalog indefinitely")
	}
}

func TestConfigureSurvivesConcurrentInventoryPublication(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Method string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		switch req.Method {
		case "initialize":
			close(entered)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			_, _ = fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{"capabilities":{"tools":{}}}}`)
		case "tools/list":
			_, _ = fmt.Fprint(w, `{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"search"}]}}`)
		default:
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	defer srv.Close()
	m := NewManager(Options{StateDirectory: t.TempDir(), PluginsDirectory: t.TempDir()})
	defer m.Close()
	writePublicationFile(t, filepath.Join(m.pluginsDir, "demo.json"), fmt.Sprintf(`{"id":"demo","name":"Demo","connectors":[{"id":"docs","name":"Docs","transport":"http","url":%q}]}`, srv.URL))
	m.Discover(t.Context(), nil)
	fp := consent(t, m, "demo")
	done := make(chan error, 1)
	go func() {
		_, err := m.Configure(t.Context(), ConfigureInput{PluginID: "demo", Enabled: new(true), Fingerprint: fp})
		done <- err
	}()
	select {
	case <-entered:
	case e := <-done:
		t.Fatalf("no probe %v", e)
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("timeout")
	}
	m.Discover(t.Context(), nil)
	writePublicationFile(t, filepath.Join(m.pluginsDir, "other", "manifest.json"), `{"id":"other","name":"Other"}`)
	writePublicationFile(t, filepath.Join(m.pluginsDir, "other", "skills", "notes", "SKILL.md"), "---\nname: notes\ndescription: Notes\n---\nNotes")
	enablePackage(t, m, "other")
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	restored := NewManager(Options{StateDirectory: m.stateDir, PluginsDirectory: m.pluginsDir})
	defer restored.Close()
	state, err := restored.loadGrants()
	if err != nil || !state.Plugins["other"].enabled() || !state.Plugins["demo"].enabled() {
		t.Fatal("lost concurrent save", err)
	}
}
