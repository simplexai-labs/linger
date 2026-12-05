package provider

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
)

func TestDSHModelInvokeUsesHeadlessJSONAndExplicitModelPatch(t *testing.T) {
	invoker, record := newDSHInvokeFixture(t, "success", nil)
	result := invoker.Invoke(t.Context(), ModelInvokeRequest{
		RuntimeType: "dsh", Mode: ModelInvokeStructured, Model: `["fake-provider","fake-model"]`,
		ReasoningEffort: "high", Instructions: "Answer in JSON.", Input: "fixture input",
		OutputSchema: json.RawMessage(`{"type":"object","properties":{"answer":{"type":"string"}}}`),
		Timeout:      time.Minute,
	})
	if result.Outcome != ModelInvokeCompleted {
		t.Logf("record path: %s", record)
	}
	if result.Outcome != ModelInvokeCompleted || result.Text != `{"answer":"fixture"}` ||
		result.Model != `["fake-provider","fake-model"]` || result.RuntimeVersion != "0.2.2-rc.5" {
		t.Fatalf("result = %+v", result)
	}
	request := readOneDSHInvokeRecord(t, record)
	args := stringSlice(request["args"])
	if argValue(args, "--profile") != "headless" || argValue(args, "--json") != "-" {
		t.Fatalf("headless args = %q", args)
	}
	if request["permissionMode"] != "read-only" {
		t.Fatalf("headless permission mode = %#v", request["permissionMode"])
	}
	for _, flag := range []string{"--permission-mode", "--approval-policy"} {
		if argValue(args, flag) != "" {
			t.Fatalf("interactive permission flag %s supplied to headless DSH: %q", flag, args)
		}
	}
	if argValue(args, "--patch") == "" || !strings.Contains(strings.Join(args, " "), "cordis.patch.yml") {
		t.Fatalf("provider patch was not retained: %q", args)
	}
	for _, arg := range args {
		if arg == "--model" || arg == "--reasoning-effort" || strings.Contains(arg, "fixture input") {
			t.Fatalf("unsupported flag or prompt in argv: %q", args)
		}
	}
	if request["permissionMode"] != "read-only" || request["profile"] != "headless" || request["cwd"] == "" {
		t.Fatalf("record = %+v", request)
	}
	prompt := request["prompt"].(string)
	if !strings.HasPrefix(prompt, "Answer in JSON.\n\n<input>\nfixture input\n\nReturn only a JSON object matching this schema:\n") ||
		!strings.Contains(prompt, `"answer"`) || !strings.HasSuffix(prompt, "\n</input>\n") {
		t.Fatalf("prompt = %q", prompt)
	}
	patch, err := os.ReadFile(filepath.Join(filepath.Dir(record), "model-patch.yml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"id: agent-default-model", `provider: "fake-provider"`, `model: "fake-model"`, `reasoningEffort: "high"`,
	} {
		if !strings.Contains(string(patch), want) {
			t.Fatalf("patch lacks %q: %s", want, patch)
		}
	}
	patches := stringSlice(request["patches"])
	if len(patches) != 2 {
		t.Fatalf("model and provider patches = %q", patches)
	}
	providerPatch, err := os.ReadFile(filepath.Join(filepath.Dir(record), "provider-patch.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(providerPatch), "fake-provider") || !strings.Contains(string(providerPatch), "fake-model") {
		t.Fatalf("provider patch was lost: %s", providerPatch)
	}
	if strings.Contains(string(patch), "fake-provider\\\",") || strings.Contains(string(patch), "TEAMHUB_") {
		t.Fatalf("patch contains unexpected data: %s", patch)
	}
	if request["sourceHome"] == request["home"] || request["sourceProfile"] != "acp" {
		t.Fatalf("DSH home/profile was not isolated: %+v", request)
	}
}

func TestDSHModelInvokeUsesCatalogDefaultAndProviderModelSpelling(t *testing.T) {
	invoker, record := newDSHInvokeFixture(t, "success", func(installed *ModelInvokeRuntime) {
		installed.DefaultModel = "fake-default/fake-chat"
	})
	result := invoker.Invoke(t.Context(), ModelInvokeRequest{
		RuntimeType: "dsh", Mode: ModelInvokeText, Input: "hello", ReasoningEffort: "low", Timeout: time.Minute,
	})
	if result.Outcome != ModelInvokeCompleted || result.Model != "fake-default/fake-chat" {
		t.Fatalf("result = %+v", result)
	}
	_ = readOneDSHInvokeRecord(t, record)
	patch, err := os.ReadFile(filepath.Join(filepath.Dir(record), "model-patch.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(patch), `provider: "fake-default"`) ||
		!strings.Contains(string(patch), `model: "fake-chat"`) ||
		!strings.Contains(string(patch), `reasoningEffort: "low"`) {
		t.Fatalf("patch = %s", patch)
	}
}

func TestDSHModelInvokeRequiresValidModelSelector(t *testing.T) {
	for _, model := range []string{"fixture-model-without-provider", `["only-one"]`, `["","fake-model"]`} {
		invoker, _ := newDSHInvokeFixture(t, "success", nil)
		result := invoker.Invoke(t.Context(), ModelInvokeRequest{RuntimeType: "dsh", Mode: ModelInvokeText, Model: model, Input: "hello"})
		if result.Outcome == ModelInvokeCompleted {
			t.Fatalf("model %q: result = %+v", model, result)
		}
	}
}

func TestDSHModelInvokeMapsStructuredErrors(t *testing.T) {
	for _, test := range []struct {
		name   string
		mode   string
		events string
		exit   string
		want   string
	}{
		{name: "error event without code stays failed", mode: "auth-event", want: ModelInvokeFailed},
		{name: "error event failed", mode: "failed-event", want: ModelInvokeFailed},
		{name: "final auth", mode: "final-auth", want: ModelInvokeAuthRequired},
		{name: "final failed", mode: "final-failed", want: ModelInvokeFailed},
		{name: "final model unavailable", mode: "final-model", want: ModelInvokeRuntimeIncompatible},
		{name: "final context", mode: "final-context", want: ModelInvokeContextTooLong},
		{name: "nonzero exit after final", mode: "success", exit: "7", want: ModelInvokeFailed},
		{name: "no final", mode: "no-final", want: ModelInvokeFailed},
		{name: "empty final", mode: "empty-final", want: ModelInvokeFailed},
	} {
		t.Run(test.name, func(t *testing.T) {
			invoker, _ := newDSHInvokeFixture(t, test.mode, nil)
			run := invoker.Run
			invoker.Run = func(ctx context.Context, command *exec.Cmd) error {
				err := run(ctx, command)
				if test.exit != "" {
					if err == nil {
						err = fmt.Errorf("fixture requested exit %s", test.exit)
					}
					return fmt.Errorf("fixture exit %s: %w", test.exit, err)
				}
				return err
			}
			result := invoker.Invoke(t.Context(), ModelInvokeRequest{
				RuntimeType: "dsh", Mode: ModelInvokeText, Model: "fake-provider/fake-model", Input: "hello", Timeout: time.Minute,
			})
			if result.Outcome != test.want || result.Reason == "" {
				t.Fatalf("result = %+v, want %s", result, test.want)
			}
		})
	}
}

func TestDSHModelInvokeTimeout(t *testing.T) {
	invoker, _ := newDSHInvokeFixture(t, "wait", nil)
	result := invoker.Invoke(t.Context(), ModelInvokeRequest{
		RuntimeType: "dsh", Mode: ModelInvokeText, Model: "fake-provider/fake-model", Input: "hello", Timeout: 100 * time.Millisecond,
	})
	if result.Outcome != ModelInvokeTimedOut || result.Reason != "Model invocation timed out" {
		t.Fatalf("result = %+v", result)
	}
}

func TestDSHModelInvokeCancellation(t *testing.T) {
	invoker, _ := newDSHInvokeFixture(t, "wait", nil)
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(50*time.Millisecond, cancel)
	result := invoker.Invoke(ctx, ModelInvokeRequest{
		RuntimeType: "dsh", Mode: ModelInvokeText, Model: "fake-provider/fake-model", Input: "hello", Timeout: time.Minute,
	})
	if result.Outcome != ModelInvokeCanceled {
		t.Fatalf("result = %+v", result)
	}
}

func TestDSHModelInvokeOutputLimits(t *testing.T) {
	for _, mode := range []string{"large-final", "large-stream"} {
		t.Run(mode, func(t *testing.T) {
			invoker, _ := newDSHInvokeFixture(t, mode, nil)
			result := invoker.Invoke(t.Context(), ModelInvokeRequest{
				RuntimeType: "dsh", Mode: ModelInvokeText, Model: "fake-provider/fake-model", Input: "hello", Timeout: time.Minute,
			})
			if result.Outcome != ModelInvokeOutputLimited || !strings.Contains(result.Reason, "exceeds 1 MiB") || len(result.Text) > ModelInvokeMaxTextBytes {
				t.Fatalf("result outcome=%q text bytes=%d reason=%q", result.Outcome, len(result.Text), result.Reason)
			}
		})
	}
}

func TestDSHModelInvokeAcceptsLargeFinalLineAndFlushesEOF(t *testing.T) {
	for _, testCase := range []struct {
		mode string
		want string
	}{
		{mode: "large-valid-line", want: strings.Repeat("x", 128<<10)},
		{mode: "unterminated-final", want: "OK"},
	} {
		t.Run(testCase.mode, func(t *testing.T) {
			invoker, _ := newDSHInvokeFixture(t, testCase.mode, nil)
			result := invoker.Invoke(t.Context(), ModelInvokeRequest{
				RuntimeType: "dsh", Mode: ModelInvokeText, Model: "fake-provider/fake-model", Input: "hello", Timeout: time.Minute,
			})
			if result.Outcome != ModelInvokeCompleted || result.Text != testCase.want {
				t.Fatalf("result outcome=%q text bytes=%d reason=%q", result.Outcome, len(result.Text), result.Reason)
			}
		})
	}
}

func TestDSHModelInvokeRejectsWorkspaceMode(t *testing.T) {
	invoker, _ := newDSHInvokeFixture(t, "success", nil)
	result := invoker.Invoke(t.Context(), ModelInvokeRequest{
		RuntimeType: "dsh", Mode: ModelInvokeWorkspace, Model: "fake-provider/fake-model", Input: "hello", Timeout: time.Minute,
	})
	if result.Outcome != ModelInvokeUnsupported {
		t.Fatalf("workspace result = %+v, want unsupported", result)
	}
}

func TestDSHModelInvokeOmitsUnsupportedReasoningEffort(t *testing.T) {
	invoker, record := newDSHInvokeFixture(t, "success", nil)
	installed, ok, err := invoker.Lookup(t.Context(), "dsh")
	if err != nil || !ok {
		t.Fatalf("Lookup() = %v, %v", ok, err)
	}
	if err := os.WriteFile(installed.Environment["DSH_PROVIDER_PATCH_PATH"], []byte("- id: llm-pi-ai\n  config:\n    providers:\n      fake-provider:\n        models:\n          - id: fake-model\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	result := invoker.Invoke(t.Context(), ModelInvokeRequest{
		RuntimeType: "dsh", Mode: ModelInvokeText, Model: "fake-provider/fake-model", Input: "hello", ReasoningEffort: "high", Timeout: time.Minute,
	})
	if result.Outcome != ModelInvokeCompleted {
		t.Fatalf("result = %+v", result)
	}
	_ = readOneDSHInvokeRecord(t, record)
	patch, err := os.ReadFile(filepath.Join(filepath.Dir(record), "model-patch.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(patch), "reasoningEffort") {
		t.Fatalf("unsupported effort was written: %s", patch)
	}
}

func TestDSHModelInvokeReadsReasoningEffortsFromDefaultProviderOverlay(t *testing.T) {
	invoker, record := newDSHInvokeFixture(t, "success", nil)
	installed, ok, err := invoker.Lookup(t.Context(), "dsh")
	if err != nil || !ok {
		t.Fatalf("Lookup() = %v, %v", ok, err)
	}
	overlay := filepath.Join(installed.Environment["DSH_HOME"], "provider-overlay.yml")
	if err := os.MkdirAll(filepath.Dir(overlay), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(overlay, []byte("- id: llm-pi-ai\n  config:\n    providers:\n      fake-provider:\n        models:\n          - id: fake-model\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	installed.Environment["DSH_PROVIDER_PATCH_PATH"] = ""
	result := invoker.Invoke(t.Context(), ModelInvokeRequest{
		RuntimeType: "dsh", Mode: ModelInvokeText, Model: "fake-provider/fake-model", Input: "hello", ReasoningEffort: "high", Timeout: time.Minute,
	})
	if result.Outcome != ModelInvokeCompleted {
		t.Fatalf("result = %+v", result)
	}
	_ = readOneDSHInvokeRecord(t, record)
	patch, err := os.ReadFile(filepath.Join(filepath.Dir(record), "model-patch.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(patch), "reasoningEffort") {
		t.Fatalf("default overlay effort was not filtered: %s", patch)
	}
}

func TestDSHModelInvokeDoesNotUseNaturalLanguageErrorMatching(t *testing.T) {
	invoker, _ := newDSHInvokeFixture(t, "misleading-event", nil)
	result := invoker.Invoke(t.Context(), ModelInvokeRequest{
		RuntimeType: "dsh", Mode: ModelInvokeText, Model: "fake-provider/fake-model", Input: "hello", Timeout: time.Minute,
	})
	if result.Outcome != ModelInvokeFailed {
		t.Fatalf("prose selected outcome: %+v", result)
	}
}

func TestDSHInvokeEventsReadFinalText(t *testing.T) {
	events := &dshInvokeEvents{}
	_, _ = io.WriteString(events,
		`{"type":"session","sessionId":"session-fixture"}`+"\n"+
			`{"type":"text","text":"discarded draft"}`+"\n"+
			`{"type":"final","sessionId":"session-fixture","reason":{"kind":"completed"},"text":"final answer"}`+"\n")
	result, err := events.reply()
	if err != nil || result.Text != "final answer" {
		t.Fatalf("result = %+v, error = %v", result, err)
	}
}

func TestDSHInvokeModelSelectors(t *testing.T) {
	for _, test := range []struct {
		selector, provider, model string
		ok                        bool
	}{
		{selector: `["fake-provider","fake-model"]`, provider: "fake-provider", model: "fake-model", ok: true},
		{selector: " fake-provider / fake-model ", provider: "fake-provider", model: "fake-model", ok: true},
		{selector: "fake-model", provider: "fake-model", ok: false},
		{selector: `["fake-provider"]`, provider: `["fake-provider"]`, ok: false},
		{selector: "fake-provider/", provider: "fake-provider", ok: false},
		{selector: "fake-provider/fake\x00model", provider: "fake-provider", model: "fake\x00model", ok: false},
	} {
		provider, model, ok := dshInvokeModel(test.selector)
		if provider != test.provider || model != test.model || ok != test.ok {
			t.Fatalf("dshInvokeModel(%q) = (%q, %q, %v)", test.selector, provider, model, ok)
		}
	}
}

func TestDSHModelInvocationDoesNotMutateRuntimeEnvironment(t *testing.T) {
	installed := ModelInvokeRuntime{ExecutablePath: "fake-dsh", Environment: map[string]string{
		"DSH_HOME": "source-home", "DSH_PROFILE": "acp", "DSH_PERMISSION_MODE": "workspace-write",
		"LINGER_RUNNER_TOKEN": "fixture-secret", "TEAMHUB_TOKEN": "fixture-secret",
	}}
	environment := modelInvokeEnvironment(installed.Environment, "scratch")
	environment["DSH_HOME"] = "private-home"
	environment["DSH_PERMISSION_MODE"] = "read-only"
	for _, key := range []string{"DSH_HOME", "DSH_PERMISSION_MODE"} {
		if installed.Environment[key] == environment[key] {
			t.Fatalf("source environment %s was not isolated: %+v", key, installed.Environment)
		}
	}
	if environment["DSH_PROFILE"] != "acp" {
		t.Fatalf("caller profile changed: %+v", environment)
	}
	for _, key := range []string{"LINGER_RUNNER_TOKEN", "TEAMHUB_TOKEN"} {
		if _, ok := environment[key]; ok {
			t.Fatalf("credential %s survived", key)
		}
	}
}

func dshInvokeHelperArgs(t *testing.T) []string {
	t.Helper()
	return []string{os.Args[0]}
}

func newDSHInvokeFixture(t *testing.T, mode string, customize func(*ModelInvokeRuntime)) (ModelInvoker, string) {
	t.Helper()
	dir := t.TempDir()
	record := filepath.Join(dir, "request.jsonl")
	if err := os.WriteFile(filepath.Join(dir, "source.patch.yml"), []byte("- id: base-provider\n  config:\n    marker: base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "provider.patch.yml"), []byte("- id: llm-pi-ai\n  config:\n    providers:\n      fake-provider:\n        models:\n          - id: fake-model\n            reasoningEfforts:\n              low: {}\n              high: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	helperArgs := dshInvokeHelperArgs(t)
	installed := ModelInvokeRuntime{
		ExecutablePath: helperArgs[0],
		Version:        "0.2.2-rc.5",
		DefaultModel:   "fake-default/fake-model",
		Environment: map[string]string{
			"DSH_FAKE":                "1",
			"DSH_FAKE_MODE":           mode,
			"DSH_FAKE_RECORD":         record,
			"DSH_FAKE_SOURCE_HOME":    filepath.Join(dir, "source-home"),
			"DSH_FAKE_SOURCE_PROFILE": "acp",
			"DSH_FAKE_DEBUG":          "1",
			"DSH_HOME":                filepath.Join(dir, "source-home"),
			"DSH_PROFILE":             "acp",
			"DSH_PATCH_PATH":          filepath.Join(dir, "source.patch.yml"),
			"DSH_PROVIDER_PATCH_PATH": filepath.Join(dir, "provider.patch.yml"),
			"DSH_PERMISSION_MODE":     "workspace-write",
			"LINGER_RUNNER_TOKEN":     "fixture-secret",
			"TEAMHUB_TOKEN":           "fixture-secret",
		},
	}
	if customize != nil {
		customize(&installed)
	}
	fixture := ModelInvoker{
		TempBase:      filepath.Join(dir, "operation-tmp"),
		TeamHubCLIBin: filepath.Join(dir, "teamhub-cli"),
		Lookup: func(_ context.Context, runtimeType string) (ModelInvokeRuntime, bool, error) {
			if runtimeType != "dsh" {
				return ModelInvokeRuntime{}, false, nil
			}
			return installed, true, nil
		},
		Run: func(ctx context.Context, command *exec.Cmd) error {
			command.Path = os.Args[0]
			command.Args = append([]string{os.Args[0]}, command.Args[1:]...)
			command.Env = append(command.Env, "DSH_FAKE=1", "DSH_FAKE_MODE="+mode, "DSH_FAKE_RECORD="+record, "DSH_FAKE_SOURCE_HOME="+filepath.Join(dir, "source-home"), "DSH_FAKE_SOURCE_PROFILE=acp", "DSH_FAKE_DEBUG=1")
			lastPatch := ""
			for index, arg := range command.Args {
				if arg == "--patch" && index+1 < len(command.Args) {
					lastPatch = command.Args[index+1]
				}
			}
			for index, arg := range command.Args {
				if arg != "--patch" || index+1 >= len(command.Args) {
					continue
				}
				name := "provider-patch.yml"
				if command.Args[index+1] == lastPatch {
					name = "model-patch.yml"
				}
				if data, readErr := os.ReadFile(command.Args[index+1]); readErr == nil {
					_ = os.WriteFile(filepath.Join(dir, name), data, 0o600)
				}
			}
			return runDSHInvokeProcess(ctx, command)
		},
	}
	return fixture, record
}

func runDSHInvokeProcess(ctx context.Context, command *exec.Cmd) error {
	if err := command.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		_ = command.Process.Kill()
		<-done
		return ctx.Err()
	}
}

func init() {
	if os.Getenv("DSH_FAKE") == "1" {
		code := runDSHInvokeFake()
		_ = os.WriteFile(os.Getenv("DSH_FAKE_RECORD")+".exit", []byte(strconv.Itoa(code)), 0o600)
		os.Exit(code)
	}
}

func runDSHInvokeFake() int {
	args := os.Args[1:]
	patchIndex, profile := -1, ""
	var patches []string
	for index := 0; index+1 < len(args); index++ {
		switch args[index] {
		case "--patch":
			patches = append(patches, args[index+1])
			if patchIndex < 0 {
				patchIndex = index + 1
			}
			index++
		case "--profile":
			profile = args[index+1]
			index++
		}
	}
	jsonIndex := -1
	for index, arg := range args {
		if arg == "--json" {
			jsonIndex = index
			break
		}
	}
	if jsonIndex < 0 {
		if os.Getenv("DSH_FAKE_RECORD") != "" {
			_ = os.WriteFile(os.Getenv("DSH_FAKE_RECORD")+".debug", []byte(strings.Join(os.Args, "\n")), 0o600)
			_ = os.WriteFile(os.Getenv("DSH_FAKE_RECORD")+".env", []byte(strings.Join(os.Environ(), "\n")), 0o600)
		}
		return 2
	}
	promptBytes, _ := io.ReadAll(os.Stdin)
	record := map[string]any{
		"args": args, "profile": profile, "cwd": mustDSHCWD(), "prompt": string(promptBytes),
		"launcher":       os.Getenv("DSH_LAUNCHER_PATH"),
		"permissionMode": os.Getenv("DSH_PERMISSION_MODE"),
		"home":           os.Getenv("DSH_HOME"),
		"sourceHome":     os.Getenv("DSH_FAKE_SOURCE_HOME"),
		"sourceProfile":  os.Getenv("DSH_FAKE_SOURCE_PROFILE"),
	}
	if patchIndex >= 0 {
		record["patch"] = args[patchIndex]
	}
	record["patches"] = patches
	if source := os.Getenv("DSH_FAKE_SOURCE_HOME"); source != "" {
		if err := os.MkdirAll(source, 0o700); err != nil {
			return 3
		}
		_ = os.WriteFile(filepath.Join(source, "unchanged.txt"), []byte("unchanged"), 0o600)
	}
	encoded, _ := json.Marshal(record)
	file, err := os.OpenFile(os.Getenv("DSH_FAKE_RECORD"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 3
	}
	_, _ = file.Write(append(encoded, '\n'))
	_ = file.Close()

	switch os.Getenv("DSH_FAKE_MODE") {
	case "wait":
		for {
			time.Sleep(time.Hour)
		}
	case "auth-event":
		fmt.Println(`{"type":"error","message":"authentication required"}`)
		return 1
	case "failed-event":
		fmt.Println(`{"type":"error","message":"fixture failure"}`)
		return 1
	case "final-auth":
		fmt.Println(`{"type":"final","reason":{"kind":"error","error":{"code":"authentication_required","message":"fixture auth"}},"text":""}`)
		return 1
	case "final-failed":
		fmt.Println(`{"type":"final","reason":{"kind":"error","error":{"code":"provider_error","message":"fixture provider failure"}},"text":""}`)
		return 1
	case "final-model":
		fmt.Println(`{"type":"final","reason":{"kind":"error","error":{"code":"model_not_found","message":"fixture missing model"}},"text":""}`)
		return 1
	case "final-context":
		fmt.Println(`{"type":"final","reason":{"kind":"error","error":{"code":"context_length_exceeded","message":"fixture context"}},"text":""}`)
		return 1
	case "no-final":
		fmt.Println(`{"type":"status","phase":"turn_start"}`)
		return 0
	case "empty-final":
		fmt.Println(`{"type":"final","reason":{"kind":"completed"},"text":""}`)
		return 0
	case "large-final":
		fmt.Printf(`{"type":"final","reason":{"kind":"completed"},"text":%q}`+"\n", strings.Repeat("x", ModelInvokeMaxTextBytes+1))
		return 0
	case "large-stream":
		fmt.Print(`{"type":"text","text":"`)
		fmt.Print(strings.Repeat("x", modelInvokeMaxJSONOutputBytes+1))
		fmt.Print("\"}\n")
		return 0
	case "large-line":
		fmt.Printf(`{"type":"text","text":%q}`+"\n", strings.Repeat("x", modelInvokeMaxEventLineBytes+1))
		fmt.Println(`{"type":"final","reason":{"kind":"completed"},"text":"OK"}`)
		return 0
	case "large-valid-line":
		fmt.Printf(`{"type":"final","reason":{"kind":"completed"},"text":%q}`+"\n", strings.Repeat("x", 128<<10))
		return 0
	case "unterminated-final":
		fmt.Printf(`{"type":"final","reason":{"kind":"completed"},"text":"OK"}`)
		return 0
	case "misleading-event":
		fmt.Println(`{"type":"error","message":"unauthorized invalid api key but the structured code is unknown"}`)
		return 1
	default:
		fmt.Println(`{"type":"session","sessionId":"session-fixture"}`)
		fmt.Println(`{"type":"text","text":"discarded draft"}`)
		fmt.Println(`{"type":"final","sessionId":"session-fixture","reason":{"kind":"completed"},"text":"{\"answer\":\"fixture\"}"}`)
		return 0
	}
}

func mustDSHCWD() string {
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return cwd
}

func readOneDSHInvokeRecord(t *testing.T, path string) map[string]any {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	var request map[string]any
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if err := json.Unmarshal([]byte(line), &request); err != nil {
			t.Fatalf("invalid fake DSH record: %v; raw=%q", err, line)
		}
		break
	}
	if request == nil {
		t.Fatalf("no fake DSH request: %v", scanner.Err())
	}
	for scanner.Scan() {
		if strings.TrimSpace(scanner.Text()) != "" {
			t.Fatal("fake DSH ran more than once")
		}
	}
	return request
}

func stringSlice(value any) []string {
	items, _ := value.([]any)
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, fmt.Sprint(item))
	}
	return out
}

func TestDSHModelInvokeUsesBundledWindowsLauncher(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows DSH launcher wiring")
	}
	root := t.TempDir()
	launcher := filepath.Join(root, "computer-tools", "bin", "linger-dsh-launcher.exe")
	if err := os.MkdirAll(filepath.Dir(launcher), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(launcher, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	invoker, record := newDSHInvokeFixture(t, "success", nil)
	invoker.TeamHubCLIBin = root
	installed, ok, err := invoker.Lookup(t.Context(), "dsh")
	if err != nil || !ok {
		t.Fatalf("lookup = %+v, %v, %v", installed, ok, err)
	}
	carrierRoot := filepath.Join(root, "DeepSeek Harness")
	if err := os.MkdirAll(filepath.Join(carrierRoot, "resources"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(carrierRoot, "DeepSeek Harness.exe"), []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(carrierRoot, "resources", "app.asar"), []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	installed.ExecutablePath = filepath.Join(carrierRoot, "DeepSeek Harness.exe")
	invoker.Lookup = func(context.Context, string) (ModelInvokeRuntime, bool, error) {
		return installed, true, nil
	}
	result := invoker.Invoke(t.Context(), ModelInvokeRequest{
		RuntimeType: "dsh", Mode: ModelInvokeText, Model: "fake-provider/fake-model", Input: "hello", Timeout: time.Minute,
	})
	if result.Outcome != ModelInvokeCompleted {
		t.Fatalf("result = %+v", result)
	}
	request := readOneDSHInvokeRecord(t, record)
	if request["launcher"] != launcher {
		t.Fatalf("headless DSH launcher = %#v, want %q", request["launcher"], launcher)
	}
}

func TestDSHModelInvokeFailsClosedWithoutWindowsLauncher(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows DSH launcher wiring")
	}
	invoker, record := newDSHInvokeFixture(t, "success", nil)
	root := t.TempDir()
	carrierRoot := filepath.Join(root, "DeepSeek Harness")
	if err := os.MkdirAll(filepath.Join(carrierRoot, "resources"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(carrierRoot, "DeepSeek Harness.exe"), []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(carrierRoot, "resources", "app.asar"), []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	installed, ok, err := invoker.Lookup(t.Context(), "dsh")
	if err != nil || !ok {
		t.Fatalf("lookup = %+v, %v, %v", installed, ok, err)
	}
	installed.ExecutablePath = filepath.Join(carrierRoot, "DeepSeek Harness.exe")
	invoker.Lookup = func(context.Context, string) (ModelInvokeRuntime, bool, error) {
		return installed, true, nil
	}
	invoker.Run = func(context.Context, *exec.Cmd) error {
		t.Fatal("headless DSH started without its required launcher")
		return nil
	}
	result := invoker.Invoke(t.Context(), ModelInvokeRequest{
		RuntimeType: "dsh", Mode: ModelInvokeText, Model: "fake-provider/fake-model", Input: "hello", Timeout: time.Minute,
	})
	if result.Outcome != ModelInvokeFailed || !strings.Contains(result.Reason, "launcher_missing") {
		t.Fatalf("result = %+v, want launcher_missing failure", result)
	}
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Fatalf("headless DSH recorded a process without its launcher: %v", err)
	}
}

func TestDSHInvokeProcessHelperUsesNoTTY(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows process launch")
	}
	invoker, record := newDSHInvokeFixture(t, "success", nil)
	result := invoker.Invoke(t.Context(), ModelInvokeRequest{
		RuntimeType: "dsh", Mode: ModelInvokeText, Model: "fake-provider/fake-model", Input: "hello", Timeout: time.Minute,
	})
	if result.Outcome != ModelInvokeCompleted {
		t.Fatalf("result = %+v", result)
	}
	_ = record
}

func TestDSHInvokeNativeArgsRemainHeadlessCompatible(t *testing.T) {
	if got := native.DSHHeadlessArgs("-"); len(got) != 2 || got[0] != "--json" || got[1] != "-" {
		t.Fatalf("DSHHeadlessArgs = %q", got)
	}
}
