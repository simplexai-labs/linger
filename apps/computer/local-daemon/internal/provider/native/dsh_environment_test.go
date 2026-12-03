package native

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
)

func TestPrepareDSHInvocationMergesProvidersAndInjectsOnlyReferencedCredentials(t *testing.T) {
	home := t.TempDir()
	if err := privatefs.EnsureDir(home); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(home, "base.yml")
	provider := filepath.Join(home, "provider.yml")
	credentials := filepath.Join(home, "credentials.json")
	writeDSHFixture(t, base, dshProviderBaseFixture)
	writeDSHFixture(t, provider, dshProviderSourceFixture)
	writeDSHFixture(t, credentials, `{"FIXTURE_STEPFUN_KEY":"fixture-step-secret","FIXTURE_QINIUYUN_KEY":"fixture-qiniu-secret","UNRELATED_KEY":"must-not-leak"}`)
	env := map[string]string{
		"DSH_HOME":            home,
		"DSH_PATCH_PATH":      base,
		DSHProviderPatchEnv:   provider,
		DSHCredentialsEnv:     credentials,
		"FIXTURE_STEPFUN_KEY": "environment-wins",
	}
	inv, release, err := PrepareDSHInvocation("dsh", env, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	got := invocationEnvironment(inv)
	if got["FIXTURE_STEPFUN_KEY"] != "environment-wins" {
		t.Fatalf("explicit credential did not win: %q", got["FIXTURE_STEPFUN_KEY"])
	}
	if got["FIXTURE_QINIUYUN_KEY"] != "fixture-qiniu-secret" {
		t.Fatalf("referenced credential was not injected: %q", got["FIXTURE_QINIUYUN_KEY"])
	}
	if got["UNRELATED_KEY"] != "" || got["FIXTURE_LOCAL_KEY"] != "" {
		t.Fatalf("unreferenced credential was injected: %#v", got)
	}
	merged, err := os.ReadFile(got["DSH_PATCH_PATH"])
	if err != nil {
		t.Fatal(err)
	}
	models, err := DSHProviderModels(merged)
	if err != nil || len(models) != 3 {
		t.Fatalf("merged models = %+v, error = %v", models, err)
	}
	if strings.Contains(string(merged), "fixture-step-secret") || strings.Contains(string(merged), "fixture-qiniu-secret") {
		t.Fatal("credential value was written into provider overlay")
	}
	if inv.Program != "dsh" || len(inv.Leading) < 4 || inv.Leading[0] != "--patch" || inv.Leading[1] != got["DSH_PATCH_PATH"] {
		t.Fatalf("invocation does not use merged overlay: %#v", inv)
	}
}

func TestPrepareDSHInvocationForCallAddsImplicitProviderPatch(t *testing.T) {
	home := t.TempDir()
	provider := filepath.Join(home, "provider-overlay.yml")
	writeDSHFixture(t, provider, dshProviderSourceFixture)
	initial := NewInvocation("dsh", []string{"--profile", "acp"}).WithEnvironment(map[string]string{
		"DSH_HOME":    home,
		"DSH_PROFILE": "acp",
	})
	prepared, release, err := PrepareDSHInvocationForCall(initial, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if len(prepared.Leading) != 4 || prepared.Leading[0] != "--patch" ||
		prepared.Leading[2] != "--profile" || prepared.Leading[3] != "acp" {
		t.Fatalf("implicit provider patch was not inserted before profile: %v", prepared.Leading)
	}
	if _, err := os.Stat(prepared.Leading[1]); err != nil {
		t.Fatalf("provider patch does not exist: %v", err)
	}
	if !reflect.DeepEqual(initial.Leading, []string{"--profile", "acp"}) {
		t.Fatalf("source invocation was mutated: %v", initial.Leading)
	}
}

func TestPrepareDSHInvocationDoesNotMutateSourceEnvironment(t *testing.T) {
	home := t.TempDir()
	provider := filepath.Join(home, "provider.yml")
	writeDSHFixture(t, provider, dshProviderSourceFixture)
	env := map[string]string{
		"DSH_HOME":          home,
		DSHProviderPatchEnv: provider,
	}
	before, _ := json.Marshal(env)
	inv, release, err := PrepareDSHInvocation("dsh", env, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	release()
	after, _ := json.Marshal(env)
	if string(before) != string(after) {
		t.Fatalf("source environment mutated: before=%s after=%s", before, after)
	}
	if _, exists := invocationEnvironment(inv)["FIXTURE_STEPFUN_KEY"]; exists {
		t.Fatal("missing optional credential file produced a credential")
	}
}

func TestPrepareDSHInvocationRejectsExplicitMissingProviderPatch(t *testing.T) {
	_, _, err := PrepareDSHInvocation("dsh", map[string]string{
		DSHProviderPatchEnv: filepath.Join(t.TempDir(), "missing.yml"),
	}, t.TempDir())
	if err == nil {
		t.Fatal("explicit missing provider patch was accepted")
	}
}

func TestPrepareDSHInvocationRejectsMalformedProviderPatch(t *testing.T) {
	home := t.TempDir()
	provider := filepath.Join(home, "provider.yml")
	writeDSHFixture(t, provider, "- id: [\n")
	_, _, err := PrepareDSHInvocation("dsh", map[string]string{
		"DSH_HOME":          home,
		DSHProviderPatchEnv: provider,
	}, t.TempDir())
	if err == nil {
		t.Fatal("invalid provider patch was accepted")
	}
}

func TestPrepareDSHInvocationReleaseRemovesTemporaryOverlay(t *testing.T) {
	home := t.TempDir()
	provider := filepath.Join(home, "provider.yml")
	writeDSHFixture(t, provider, dshProviderSourceFixture)
	temp := t.TempDir()
	inv, release, err := PrepareDSHInvocation("dsh", map[string]string{
		"DSH_HOME":          home,
		DSHProviderPatchEnv: provider,
	}, temp)
	if err != nil {
		t.Fatal(err)
	}
	path := invocationEnvironment(inv)["DSH_PATCH_PATH"]
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("overlay was not created: %v", err)
	}
	release()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("overlay survived release: %v", err)
	}
	entries, err := os.ReadDir(temp)
	if err != nil || len(entries) != 0 {
		t.Fatalf("temporary directory was not cleaned: %v, %v", entries, err)
	}
}

func writeDSHFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := privatefs.ProtectFile(path); err != nil {
		t.Fatal(err)
	}
}
