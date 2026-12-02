package provider

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/harnessdescriptor"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
)

func TestDiscoverCustomACPHarnessReadyMissingAndGatewayFiltering(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX script")
	}
	root := t.TempDir()
	fakeACP := filepath.Join(root, "fake-opencode")
	script := `#!/bin/sh
if [ "$1" != "acp" ]; then exit 2; fi
while IFS= read -r line; do
  case "$line" in
    *'"method":"initialize"'*)
      echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentInfo":{"name":"FakeOpenCode","version":"2.4.2"},"agentCapabilities":{}}}'
      ;;
  esac
done
`
	if err := os.WriteFile(fakeACP, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	badACP := filepath.Join(root, "bad-acp")
	if err := os.WriteFile(badACP, []byte("#!/bin/sh\necho 'not json'\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	custom := []harnessdescriptor.Descriptor{
		{
			ID:       "opencode",
			Name:     "OpenCode",
			Protocol: harnessdescriptor.ProtocolACP,
			Command:  "opencode",
			Args:     []string{"acp"},
			Quirks: harnessdescriptor.Quirks{
				CancelAsNotification: true,
				Models: []harnessdescriptor.StaticModel{
					{ID: "anthropic/claude-sonnet-4", Label: "Claude Sonnet 4", Default: true, ContextWindow: 200000},
				},
			},
		},
		{
			ID:       "missing-acp",
			Name:     "Missing ACP",
			Protocol: harnessdescriptor.ProtocolACP,
			Command:  "definitely-not-installed-binary-xyz",
			Args:     []string{"acp"},
		},
		{
			ID:       "broken-acp",
			Name:     "Broken ACP",
			Protocol: harnessdescriptor.ProtocolACP,
			Command:  badACP,
		},
	}

	result, err := Discover(context.Background(), DiscoveryOptions{
		ConfiguredPaths: map[string]string{"opencode": fakeACP},
		Environment:     map[string]string{"PATH": root, "HOME": t.TempDir()},
		Runtimes:        []string{"opencode", "missing-acp", "broken-acp"},
		CustomHarnesses: custom,
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatalf("Discover failed: %v", err)
	}

	byType := map[string]RuntimeDiagnostic{}
	for _, d := range result.Diagnostics {
		byType[d.Type] = d
	}

	oc, ok := byType["opencode"]
	if !ok {
		t.Fatalf("expected opencode diagnostic in %+v", result.Diagnostics)
	}
	if oc.Status != "ready" || oc.Protocol != "acp" || oc.Version != "2.4.2" {
		t.Fatalf("unexpected opencode diagnostic: %+v", oc)
	}
	if len(oc.Models) != 1 || oc.Models[0].ID != "anthropic/claude-sonnet-4" || !oc.Models[0].IsDefault || oc.Models[0].ContextWindow != 200000 {
		t.Fatalf("unexpected opencode static models: %+v", oc.Models)
	}
	if _, installed := result.Installations["opencode"]; !installed {
		t.Fatal("expected ready opencode in Installations map")
	}

	missing, ok := byType["missing-acp"]
	if !ok || missing.Status != "not_installed" {
		t.Fatalf("expected missing-acp not_installed, got %+v (ok=%v)", missing, ok)
	}

	broken, ok := byType["broken-acp"]
	if !ok || broken.Status != "incompatible" {
		t.Fatalf("expected broken-acp incompatible, got %+v (ok=%v)", broken, ok)
	}

	// GatewayDiagnostics never emits custom harness IDs on the wire while the
	// Runner Gateway contract accepts built-in runtime types only.
	codexDiag := RuntimeDiagnostic{Type: "codex", Status: "ready", Protocol: "app-server"}
	gateway := GatewayDiagnostics([]RuntimeDiagnostic{codexDiag, oc, missing, broken})
	if len(gateway) != 1 || gateway[0].Type != "codex" {
		t.Fatalf("GatewayDiagnostics leaked custom harnesses: %+v", gateway)
	}
}

func TestModelInvokerRejectsRegisteredCustomACPHarness(t *testing.T) {
	desc := harnessdescriptor.Descriptor{
		ID:       "custom-invoke-test",
		Name:     "Custom Invoke Test",
		Protocol: harnessdescriptor.ProtocolACP,
		Command:  "custom-invoke-test",
		Args:     []string{"acp"},
	}
	if err := native.RegisterCustomHarness(desc); err != nil {
		t.Fatalf("RegisterCustomHarness failed: %v", err)
	}
	t.Cleanup(func() { native.UnregisterCustomHarness(desc.ID) })

	called := false
	invoker := ModelInvoker{
		Lookup: func(context.Context, string) (ModelInvokeRuntime, bool, error) {
			called = true
			return ModelInvokeRuntime{
				ExecutablePath: filepath.Join(t.TempDir(), "custom-invoke-test"),
				Environment:    map[string]string{"HOME": t.TempDir()},
			}, true, nil
		},
		Run: func(context.Context, *exec.Cmd) error {
			called = true
			return nil
		},
	}

	result := invoker.Invoke(context.Background(), ModelInvokeRequest{
		RuntimeType: desc.ID,
		Mode:        ModelInvokeText,
		Input:       "hello",
	})
	if result.Outcome != ModelInvokeRuntimeUnavailable {
		t.Fatalf("custom harness model_invoke outcome = %+v, want %q", result, ModelInvokeRuntimeUnavailable)
	}
	if called {
		t.Fatal("ModelInvoker must not look up or execute a custom ACP harness as a built-in runtime")
	}
}
