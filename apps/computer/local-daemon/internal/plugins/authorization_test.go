package plugins

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

func TestConnectorAuthorization(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX shell")
	}
	root := t.TempDir()
	put := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0700); err != nil {
			t.Fatal(err)
		}
	}
	// A local server can require both application configuration and owner login.
	const manifest = `{"id":"sample","name":"Sample",
        "allowed_env":[{"key":"APP_CONFIG","label":"Application","secret":true,"required":true}],
        "connectors":[{"id":"chat","name":"Chat","transport":"stdio","command":"demo","auth_env":"APP_CONFIG"}]}`
	put("sample.json", manifest)
	put("demo", `#!/bin/sh
while IFS= read -r line; do
 case "$line" in
  *'"initialize"'*)
   state=required
   if test -f "$HOME/session";then state=ready;fi
   echo '{"jsonrpc":"2.0","id":1,"result":{"capabilities":{"experimental":{"other":true,"io.linger/authorization":{"state":"'$state'"}},"tools":{}}}}' ;;
  *'"tools/list"'*)
   if test -f "$HOME/session"; then
    echo '{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"lookup"}]}}'
   else
    echo '{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"locked","data":{"code":"authentication_required"}}}'
   fi ;;
  *'"tools/call"'*)
   /bin/rm -f "$HOME/session"
   echo '{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"locked","data":{"code":"authentication_required"}}}' ;;
  *'"io.linger/authorize"'*)
   if test -f "$HOME/hold"; then
     /bin/sleep 6 &
     echo $! > "$HOME/child"
     wait
   fi
   test "$APP_CONFIG" = "sample" || exit 1
   echo start >> "$HOME/starts"
   while ! test -f "$HOME/session";do /bin/sleep 0.02;done
   echo '{"jsonrpc":"2.0","id":2,"result":{}}' ;;
 esac
done
`)
	m := NewManager(Options{ComputerID: "test-computer", StateDirectory: filepath.Join(root, "state"), PluginsDirectory: root, Environment: func() map[string]string { return map[string]string{"HOME": root, "PATH": root} }})
	defer m.Close()
	ctx := t.Context()
	if _, err := m.Configure(ctx, ConfigureInput{PluginID: LocalPolicyPluginID, AllowUnverified: boolPtrForTest(true)}); err != nil {
		t.Fatal(err)
	}
	fp := consent(t, m, "sample")
	enable := ConfigureInput{PluginID: "sample", Enabled: boolPtrForTest(true), Fingerprint: fp, EnvEntries: []wire.PluginEnvEntry{{Key: "APP_CONFIG", Value: "sample"}}}
	auth := ConfigureInput{PluginID: "sample", AuthorizeConnector: "chat", Fingerprint: fp}
	if _, err := m.Configure(ctx, enable); err != nil {
		t.Fatal(err)
	}
	check := func(state string) {
		t.Helper()
		c := m.Discover(ctx, nil).Plugins[0].Connectors[0]
		if c.Authorization != state || (state == "ready") != (c.ToolCount > 0) {
			t.Fatalf("expected %s, got %+v", state, c)
		}
	}
	check("required")
	enable.EnvEntries = nil
	for _, invalid := range []ConfigureInput{{PluginID: "sample", AuthorizeConnector: "chat"}, {PluginID: "sample", AuthorizeConnector: "chat", Fingerprint: fp, Enabled: enable.Enabled}} {
		if _, err := m.Configure(ctx, invalid); err == nil {
			t.Fatal("accepted an invalid request")
		}
	}
	starts := filepath.Join(root, "starts")
	if _, err := os.Stat(starts); !os.IsNotExist(err) {
		t.Fatal("passive probe attempted login")
	}
	prior := m.CurrentSnapshot()
	for range 2 {
		result, err := m.Configure(ctx, auth)
		if prior.Plugins[0].Connectors[0].AuthorizationAttempt != "" || m.CurrentSnapshot().Plugins[0].Connectors[0].AuthorizationAttempt != "pending" {
			t.Fatal("pending sign-in must publish a new snapshot immediately")
		}
		if err != nil || result.Connectors[0].AuthorizationAttempt != "pending" {
			t.Fatalf("login: %+v %v", result, err)
		}
	}
	if c := m.Discover(ctx, nil).Plugins[0].Connectors[0]; c.AuthorizationAttempt != "pending" || c.Authorization != "required" {
		t.Fatal("missing pending login", c)
	}
	put("session", "")
	for deadline := time.Now().Add(3 * time.Second); ; {
		m.writeMu.Lock()
		done := len(m.authorizations) == 0
		m.writeMu.Unlock()
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("authorization did not complete")
		}
		time.Sleep(10 * time.Millisecond)
	}
	check("ready")
	if got, _ := os.ReadFile(starts); string(got) != "start\n" {
		t.Fatal("login was not coalesced")
	}
	bridge := boundServers(t, m, "codex")[connectorNamespace("sample", "chat")].URL
	if got := invoke(bridge, "lookup", "{}"); !strings.Contains(got, "/mcp/test-computer/sample/chat/"+fp) {
		t.Fatal("missing owner action", got)
	}
	if c := m.MonitorSnapshot(ctx).Plugins[0].Connectors[0]; c.Authorization != "required" || c.ToolCount != 0 {
		t.Fatal("refusal left tools active", c)
	}
	check("required")
	if !strings.Contains(invoke(boundServers(t, m, "codex")[connectorNamespace("sample", "chat")].URL, "connect", "{}"), "linger:connect") {
		t.Fatal("missing sign-in after rediscovery")
	}
	put("hold", "")
	if _, err := m.Configure(ctx, auth); err != nil {
		t.Fatal(err)
	}
	var child *os.Process
	for deadline := time.Now().Add(3 * time.Second); ; {
		data, _ := os.ReadFile(filepath.Join(root, "child"))
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid > 0 {
			child, err = os.FindProcess(pid)
			if err != nil {
				t.Fatal(err)
			}
			defer child.Release()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("login helper never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	enable.Enabled = boolPtrForTest(false)
	if _, err := m.Configure(ctx, enable); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(3 * time.Second); child.Signal(syscall.Signal(0)) == nil; {
		if time.Now().After(deadline) {
			t.Fatal("login helper survived disable")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := m.Configure(ctx, auth); err == nil {
		t.Fatal("disabled plugin authorized")
	}
	enable.Enabled = boolPtrForTest(true)
	if _, err := m.Configure(ctx, enable); err != nil {
		t.Fatal(err)
	}
	put("sample.json", manifest+"\n")
	auth.Fingerprint = consent(t, m, "sample")
	if _, err := m.Configure(ctx, auth); err == nil {
		t.Fatal("replacement reused old grant")
	}
}

func TestStdioStaticListingCannotProveLogin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX shell")
	}
	for _, supportsLogin := range []bool{true, false} {
		t.Run(strconv.FormatBool(supportsLogin), func(t *testing.T) {
			root := t.TempDir()
			put := func(name, content string) {
				if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0700); err != nil {
					t.Fatal(err)
				}
			}
			put("sample.json", `{"id":"sample","name":"Sample","connectors":[{"id":"chat","name":"Chat","transport":"stdio","command":"demo"}]}`)
			capability := ""
			if supportsLogin {
				capability = `,"experimental":{"io.linger/authorization":{"state":"ready"}}`
			}
			put("demo", `#!/bin/sh
while IFS= read -r line; do
 case "$line" in
 *'"initialize"'*) echo '{"jsonrpc":"2.0","id":1,"result":{"capabilities":{"tools":{}`+capability+`}}}' ;;
 *'"tools/list"'*) echo '{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"private"},{"name":"public"}]}}' ;;
 *'"tools/call"'*)
   case "$line" in
    *'"private"'*) if ! test -f "$HOME/session";then echo '{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"locked","data":{"code":"authentication_required"}}}';continue;fi ;;
   esac
   echo '{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"ok"}]}}' ;;
 esac
done
`)
			opts := Options{ComputerID: "test-computer", StateDirectory: filepath.Join(root, "state"), PluginsDirectory: root, Environment: func() map[string]string { return map[string]string{"HOME": root, "PATH": root} }}
			m := NewManager(opts)
			defer m.Close()
			ctx := t.Context()
			if _, err := m.Configure(ctx, ConfigureInput{PluginID: LocalPolicyPluginID, AllowUnverified: boolPtrForTest(true)}); err != nil {
				t.Fatal(err)
			}
			if _, err := m.Configure(ctx, ConfigureInput{PluginID: "sample", Enabled: boolPtrForTest(true), Fingerprint: consent(t, m, "sample")}); err != nil {
				t.Fatal(err)
			}
			call := func(tool string) string {
				return invoke(boundServers(t, m, "codex")[connectorNamespace("sample", "chat")].URL, tool, "{}")
			}
			if got := call("private"); strings.Contains(got, "linger:connect") != supportsLogin {
				t.Fatal(got)
			}
			m = NewManager(opts)
			defer m.Close()
			check := func(status string) {
				c := m.Discover(ctx, nil).Plugins[0].Connectors[0]
				if c.Status != status || (c.Authorization != "") != supportsLogin {
					t.Fatalf("want %s, got %+v", status, c)
				}
			}
			check("authentication_required")
			if !strings.Contains(call("public"), "ok") {
				t.Fatal("unrelated tool was lost")
			}
			check("authentication_required")
			put("session", "")
			if !strings.Contains(call("private"), "ok") {
				t.Fatal("could not recover after terminal login")
			}
			check("ready")
		})
	}
}

func TestStdioProbeKeepsProviderErrorsLocal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX shell")
	}
	const marker = "opaqueConfiguredValue"
	var logs bytes.Buffer
	old := slog.Default()
	defer slog.SetDefault(old)
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	for _, stage := range []string{"handshake", "tools/list"} {
		t.Run(stage, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "demo")
			script := `#!/bin/sh
read -r line
id=1
if test "$STAGE" = "tools/list"; then
 echo '{"jsonrpc":"2.0","id":1,"result":{"capabilities":{"tools":{}}}}'
 read -r line
 read -r line
 id=2
fi
echo '{"jsonrpc":"2.0","id":'$id',"error":{"code":-32000,"message":"rejected '$APP_CONFIG'"}}'
read -r line
`
			if err := os.WriteFile(path, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			result := probeMCPConnector(t.Context(), resolvedConnector{spec: ConnectorSpec{ID: "demo", Name: "Demo", Transport: "stdio"}, executablePath: path, env: map[string]string{"APP_CONFIG": marker, "STAGE": stage}})
			if result.status != "error" || !strings.Contains(result.message, stage) || strings.Contains(result.message, marker) || strings.Contains(logs.String(), marker) {
				t.Error("probe must report only the failure stage")
			}
		})
	}
}

func TestOfficialConnectorSignsInWithTheSwitchOff(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX shell")
	}
	m := NewManager(Options{StateDirectory: t.TempDir(), PluginsDirectory: t.TempDir(), TempBase: t.TempDir()})
	defer m.Close()
	root := filepath.Join(m.pluginsDir, "sample")
	writePublicationFile(t, filepath.Join(root, "manifest.json"), `{"id":"sample","name":"Sample","connectors":[{"id":"chat","name":"Chat","transport":"stdio","command":"chat"}]}`)
	writePublicationFile(t, filepath.Join(root, "bin", "chat"), `#!/bin/sh
while IFS= read -r line; do
 case "$line" in
  *'"initialize"'*) echo '{"jsonrpc":"2.0","id":1,"result":{"capabilities":{"experimental":{"io.linger/authorization":{"state":"required"}},"tools":{}}}}' ;;
  *'"tools/list"'*) echo '{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"locked","data":{"code":"authentication_required"}}}' ;;
 esac
done
`)
	if err := os.Chmod(filepath.Join(root, "bin", "chat"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeReceipt(t, root, officialMarketplace)
	enablePackage(t, m, "sample")
	diag, err := m.Configure(t.Context(), ConfigureInput{PluginID: "sample", AuthorizeConnector: "chat", Fingerprint: consent(t, m, "sample")})
	if err != nil || diag.Connectors[0].AuthorizationAttempt != "pending" {
		t.Fatalf("sign-in did not start: %+v %v", diag.Connectors, err)
	}
}
