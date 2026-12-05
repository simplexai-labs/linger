package native

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestProbeDSHHandshakeAndCatalog(t *testing.T) {
	inv, _ := dshFixtureInvocation(t, "normal")
	probe, err := ProbeDSH(t.Context(), inv, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if probe.AuthenticationRequired || len(probe.Models.Models) != 2 {
		t.Fatalf("probe = %+v", probe)
	}
	for _, model := range probe.Models.Models {
		if model.Provider != "dsh" || model.Effort == nil || len(model.Effort.Options) != 4 {
			t.Fatalf("model = %+v", model)
		}
	}
}

func TestProbeDSHAuthenticationRequired(t *testing.T) {
	inv, _ := dshFixtureInvocation(t, "auth-required")
	probe, err := ProbeDSH(t.Context(), inv, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !probe.AuthenticationRequired || len(probe.Models.Models) != 0 {
		t.Fatalf("probe = %+v", probe)
	}
}

func TestProbeDSHRejectsUnrecognizableVersion(t *testing.T) {
	inv, record := dshFixtureInvocation(t, "normal")
	inv.Program = dshFakeVersionProgram(t, "not-a-version", record)
	_, err := ProbeDSH(t.Context(), inv, t.TempDir())
	if err == nil {
		t.Fatal("expected an unrecognizable DSH version to fail")
	}
}

func TestProbeDSHVersionDoesNotExposeInjectedCredential(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture is Unix-only")
	}
	home := t.TempDir()
	provider := filepath.Join(home, "provider-overlay.yml")
	credentials := filepath.Join(home, "provider-credentials.json")
	writeDSHFixture(t, provider, dshProviderSourceFixture)
	writeDSHFixture(t, credentials, `{"FIXTURE_QINIUYUN_KEY":"fixture-qiniu-secret"}`)
	program := filepath.Join(t.TempDir(), "dsh")
	body := "#!/bin/sh\nprintf '%s\\n' \"$FIXTURE_QINIUYUN_KEY\" >&2\nexit 1\n"
	if err := os.WriteFile(program, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	inv := NewInvocation(program, []string{"--profile", "acp"}).WithEnvironment(map[string]string{
		"DSH_HOME":        home,
		"DSH_PROFILE":     "acp",
		DSHCredentialsEnv: credentials,
	})
	_, err := ProbeDSH(t.Context(), inv, t.TempDir())
	if err == nil {
		t.Fatal("expected version probe to fail")
	}
	if strings.Contains(err.Error(), "fixture-qiniu-secret") {
		t.Fatalf("credential leaked through probe error: %v", err)
	}
	if !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("credential was not explicitly redacted: %v", err)
	}
}

func TestProbeDSHDeadline(t *testing.T) {
	inv, _ := dshFixtureInvocation(t, "normal")
	ctx, cancel := context.WithTimeout(t.Context(), time.Nanosecond)
	defer cancel()
	_, err := ProbeDSH(ctx, inv, t.TempDir())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v", err)
	}
}

func TestDiscoverDSHModelsRequiresCatalog(t *testing.T) {
	inv, _ := dshFixtureInvocation(t, "normal")
	models, err := DiscoverDSHModels(t.Context(), inv, t.TempDir())
	if err != nil || len(models.Models) != 2 {
		t.Fatalf("models = %+v, error = %v", models, err)
	}
}

func TestDSHLiveReplyUsesHeadlessJSONWithoutStallingFlags(t *testing.T) {
	program, record := dshLiveFixtureProgram(t)
	inv := NewInvocation(program, []string{"--profile", "headless"}).WithEnvironment(map[string]string{
		dshFakeEnv:       "1",
		dshFakeRecordEnv: record,
		"DSH_PROFILE":    "acp",
	})
	reply, err := DSHLiveReply(t.Context(), inv, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if reply != "OK" {
		t.Fatalf("reply = %q, want OK", reply)
	}
	requests := dshFixtureRequests(t, record)
	if len(requests) != 1 || requests[0]["method"] != "headless" {
		t.Fatalf("requests = %+v", requests)
	}
	request := requests[0]
	args, ok := request["args"].([]any)
	if !ok || len(args) != 2 || args[0] != "--json" || args[1] != "Reply with exactly: OK" {
		t.Fatalf("headless args = %#v", request["args"])
	}
	for _, arg := range args {
		if arg == "--permission-mode" || arg == "--approval-policy" {
			t.Fatalf("stalling permission flag present: %v", args)
		}
	}
	if request["permissionMode"] != "read-only" {
		t.Fatalf("permission mode = %#v, want read-only", request["permissionMode"])
	}
}

func dshLiveFixtureProgram(t *testing.T) (string, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture is Unix-only")
	}
	dir := t.TempDir()
	record := filepath.Join(dir, "headless.jsonl")
	program := filepath.Join(dir, "dsh")
	body := "#!/bin/sh\n" +
		"export NATIVE_DSH_FAKE=1 DSH_FAKE_RECORD='" + record + "'\n" +
		"exec '" + os.Args[0] + "' \"$@\"\n"
	if err := os.WriteFile(program, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return program, record
}

func dshFakeVersionProgram(t *testing.T, version, record string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture is Unix-only")
	}
	dir := t.TempDir()
	program := filepath.Join(dir, "dsh")
	body := "#!/bin/sh\n" +
		"for arg in \"$@\"; do if [ \"$arg\" = \"--version\" ]; then echo '" + version + "'; exit 0; fi; done\n" +
		"export NATIVE_DSH_FAKE=1 DSH_FAKE_RECORD='" + record + "'\n" +
		"exec '" + os.Args[0] + "' \"$@\"\n"
	if err := os.WriteFile(program, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return program
}
