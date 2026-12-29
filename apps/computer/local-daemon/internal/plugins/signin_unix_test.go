//go:build !windows

package plugins

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

// The fake CLI answers ACP without an account, as real ones can, so only the
// sign-in itself tells whether the owner finished.
const signInCLI = `#!/bin/sh
case "$1" in
--version) echo 1.0; exit 0 ;;
login)
  echo $$ >> "$HOME/logins"
  echo "$REGION" > "$HOME/region"
  while ! test -f "$HOME/answer"; do /bin/sleep 0.02; done
  read -r answer < "$HOME/answer"
  /bin/rm -f "$HOME/answer"
  case "$answer" in
    approve) /bin/mkdir -p "$HOME/.demo"; echo "token $$" > "$HOME/.demo/auth.json" ;;
    crash) exit 3 ;;
  esac
  exit 0 ;;
esac
while IFS= read -r line; do
  case "$line" in
    *'"initialize"'*) echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{}}}' ;;
    *'"session/new"'*)
      if test -f "$HOME/reject"; then
        echo '{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"Authentication required"}}'
      else
        echo '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"s","configOptions":[{"id":"model","currentValue":"fast","options":[{"value":"fast","name":"Fast"}]}]}}'
      fi
      exit 0 ;;
  esac
done
`

type signInFixture struct {
	*testing.T
	home    string
	options Options
	m       *Manager
	fp      string
}

func newSignInFixture(t *testing.T, fields string) *signInFixture {
	t.Helper()
	f := &signInFixture{T: t, home: t.TempDir()}
	f.put("demo", signInCLI)
	f.put("plugins/demo.json", `{"id":"demo","name":"Demo","runtime":{"command":"demo","args":["acp"],"login_args":["login"]`+fields+`}`)
	f.options = Options{
		StateDirectory: filepath.Join(f.home, "state"), PluginsDirectory: filepath.Join(f.home, "plugins"), TempBase: f.home,
		Environment: func() map[string]string { return map[string]string{"HOME": f.home, "PATH": f.home} },
	}
	f.m = NewManager(f.options)
	t.Cleanup(f.m.Close)
	f.configure(ConfigureInput{PluginID: LocalPolicyPluginID, AllowUnverified: new(true)})
	f.fp = consent(t, f.m, "demo")
	return f
}

func (f *signInFixture) put(name, content string) {
	f.Helper()
	path := filepath.Join(f.home, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		f.Fatal(err)
	}
	if err := os.WriteFile(path+".tmp", []byte(content), 0o700); err != nil {
		f.Fatal(err)
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		f.Fatal(err)
	}
}

func (f *signInFixture) configure(input ConfigureInput) wire.PluginDiagnostic {
	f.Helper()
	diag, err := f.m.Configure(f.Context(), input)
	if err != nil {
		f.Fatal(err)
	}
	return diag
}

func (f *signInFixture) request() ConfigureInput {
	return ConfigureInput{PluginID: "demo", Fingerprint: f.fp, Enabled: new(true), SignIn: new(true)}
}

func (f *signInFixture) start() {
	f.Helper()
	if diag := f.configure(f.request()); diag.SignIn != "pending" {
		f.Fatalf("sign-in did not start: %+v", diag)
	}
}

func (f *signInFixture) wait(state string) wire.PluginDiagnostic {
	f.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		diag := f.m.CurrentSnapshot().Plugins[0]
		if diag.SignIn == state {
			return diag
		}
		if time.Now().After(deadline) {
			f.Fatalf("expected %s, got %+v", state, diag)
		}
	}
}

// pids waits until the CLI has started count sign-ins.
func (f *signInFixture) pids(count int) []string {
	f.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		raw, _ := os.ReadFile(filepath.Join(f.home, "logins"))
		if pids := strings.Fields(string(raw)); len(pids) == count {
			return pids
		}
	}
	f.Fatalf("expected %d sign-ins", count)
	return nil
}

func (f *signInFixture) stopped(pid string) {
	f.Helper()
	id, err := strconv.Atoi(pid)
	if err != nil {
		f.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); syscall.Kill(id, 0) == nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			f.Fatal("a cancelled sign-in kept running")
		}
	}
}

const keyOrAccount = `,"login_file":".demo/auth.json"},"allowed_env":[{"key":"DEMO_KEY","label":"Key","secret":true,"required":true}]`

func TestBrowserSignInReplacesTheKey(t *testing.T) {
	f := newSignInFixture(t, keyOrAccount)
	if diag := f.m.Discover(t.Context(), nil).Plugins[0]; diag.SignIn != "available" || diag.Enabled {
		t.Fatalf("unexpected first state %+v", diag)
	}
	// The CLI exits successfully after a refusal. Only its saved account counts.
	f.start()
	f.put("answer", "refuse\n")
	if diag := f.wait("failed"); diag.Enabled {
		t.Fatal("a refused sign-in enabled the plugin")
	}
	f.start()
	f.put("answer", "approve\n")
	if diag := f.wait("signed_in"); !diag.Enabled || diag.Status != "ready" || len(diag.ConfiguredEnvKeys) != 0 {
		t.Fatalf("not usable after sign-in %+v", diag)
	}
	// An unchanged file proves nothing about a second account.
	f.start()
	f.put("answer", "refuse\n")
	if diag := f.wait("failed"); !diag.Enabled || diag.Status != "ready" {
		t.Fatalf("a refused second sign-in dropped the first account %+v", diag)
	}

	f.m.Close()
	f.m = NewManager(f.options)
	t.Cleanup(f.m.Close)
	if diag := f.m.Discover(t.Context(), nil).Plugins[0]; diag.SignIn != "signed_in" || diag.Status != "ready" {
		t.Fatalf("sign-in lost after a restart %+v", diag)
	}
	raw, err := os.ReadFile(f.m.storePath())
	if err != nil || strings.Contains(string(raw), "token") {
		t.Fatal("the account must stay with the CLI", err)
	}
	// The provider can revoke an account that Linger still remembers.
	f.put("reject", "")
	f.m.mutationSeq++
	f.m.probes = newProbeCache()
	if diag := f.m.Discover(t.Context(), nil).Plugins[0]; diag.SignIn != "available" || diag.Status != "authentication_required" {
		t.Fatalf("a revoked account still looks signed in %+v", diag)
	}
}

func TestBrowserSignInUsesExitCodeWithoutLoginFile(t *testing.T) {
	f := newSignInFixture(t, "}")
	f.m.Discover(t.Context(), nil)
	f.start()
	f.put("answer", "crash\n")
	f.wait("failed")
	f.start()
	f.put("answer", "done\n")
	if diag := f.wait("signed_in"); !diag.Enabled {
		t.Fatalf("not enabled %+v", diag)
	}
}

func TestOwnerChangesReplaceAPendingSignIn(t *testing.T) {
	f := newSignInFixture(t, keyOrAccount)
	f.m.Discover(t.Context(), nil)
	f.start()
	first := f.pids(1)[0]
	// A slow CLI must not start over because the owner clicks again.
	f.start()
	f.start()
	if diag := f.configure(ConfigureInput{PluginID: "demo", Fingerprint: f.fp, SignIn: new(false)}); diag.SignIn != "available" || diag.Enabled {
		t.Fatalf("%+v", diag)
	}
	f.stopped(first)
	f.start()
	second := f.pids(2)[1]
	key := ConfigureInput{PluginID: "demo", Fingerprint: f.fp, Enabled: new(true), EnvEntries: []wire.PluginEnvEntry{{Key: "DEMO_KEY", Value: "typed"}}}
	if diag := f.configure(key); diag.SignIn != "available" || diag.Status != "ready" {
		t.Fatalf("a saved key left the sign-in open %+v", diag)
	}
	f.stopped(second)
	f.start()
	third := f.pids(3)[2]
	f.configure(ConfigureInput{PluginID: LocalPolicyPluginID, AllowUnverified: new(false)})
	f.stopped(third)
	if _, err := f.m.Configure(t.Context(), f.request()); err == nil {
		t.Fatal("ran a local program while execution is off")
	}
}

func TestBrowserSignInKeepsOtherSettings(t *testing.T) {
	f := newSignInFixture(t, `},"allowed_env":[{"key":"DEMO_KEY","label":"Key","secret":true,"required":true},{"key":"REGION","label":"Region","required":true}]`)
	f.m.Discover(t.Context(), nil)
	if _, err := f.m.Configure(t.Context(), f.request()); err == nil {
		t.Fatal("an account cannot replace a required setting")
	}
	request := f.request()
	request.EnvEntries = []wire.PluginEnvEntry{{Key: "REGION", Value: "north"}}
	f.configure(request)
	f.put("answer", "done\n")
	if diag := f.wait("signed_in"); len(diag.ConfiguredEnvKeys) != 1 || diag.Status != "ready" {
		t.Fatalf("setting not saved with the sign-in %+v", diag)
	}
	if raw, _ := os.ReadFile(filepath.Join(f.home, "region")); strings.TrimSpace(string(raw)) != "north" {
		t.Fatalf("the CLI signed in without its settings: %q", raw)
	}
}

func TestBrowserSignInRefusesUnrelatedRequests(t *testing.T) {
	f := newSignInFixture(t, keyOrAccount)
	f.m.Discover(t.Context(), nil)
	for name, change := range map[string]func(*ConfigureInput){
		"changed package": func(in *ConfigureInput) { in.Fingerprint = strings.Repeat("0", 64) },
		"not enabling":    func(in *ConfigureInput) { in.Enabled = nil },
		"cancelling too":  func(in *ConfigureInput) { in.SignIn = new(false) },
		"disabling":       func(in *ConfigureInput) { in.Enabled = new(false) },
		"uninstalling":    func(in *ConfigureInput) { in.Enabled, in.Uninstall = nil, true },
		"removing a key":  func(in *ConfigureInput) { in.ClearEnvKeys = []string{"DEMO_KEY"} },
		"a connector":     func(in *ConfigureInput) { in.Enabled, in.AuthorizeConnector = nil, "chat" },
	} {
		request := f.request()
		change(&request)
		if _, err := f.m.Configure(context.Background(), request); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	if _, err := os.Stat(filepath.Join(f.home, "logins")); !os.IsNotExist(err) {
		t.Fatal("started a refused sign-in")
	}
}

func TestOfficialPluginSignsInWithTheSwitchOff(t *testing.T) {
	f := newSignInFixture(t, "}")
	flat := filepath.Join(f.home, "plugins", "demo.json")
	manifest, err := os.ReadFile(flat)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(flat); err != nil {
		t.Fatal(err)
	}
	f.put("plugins/demo/manifest.json", string(manifest))
	writeReceipt(t, filepath.Join(f.home, "plugins", "demo"), officialMarketplace)
	f.fp = consent(t, f.m, "demo")
	f.m.Discover(t.Context(), nil)
	f.start()
	f.pids(1)
	f.configure(ConfigureInput{PluginID: LocalPolicyPluginID, AllowUnverified: new(false)})
	f.put("answer", "done\n")
	if diag := f.wait("signed_in"); !diag.Enabled || diag.Status != "ready" {
		t.Fatalf("not usable after sign-in %+v", diag)
	}
	f.start()
}
