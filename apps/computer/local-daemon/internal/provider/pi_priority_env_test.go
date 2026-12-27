package provider

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/protocol"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
)

func TestPiModelInvokeEnvironmentScopingForSkydivePriority(t *testing.T) {
	scratch := t.TempDir()
	installed := ModelInvokeRuntime{
		Environment: map[string]string{
			"PI_CODING_AGENT_DIR":        t.TempDir(),
			"linger_pi_skydive_priority": "foreground",
		},
	}

	// Managed Kit gets normalized requested priority and strips case-variant ambient keys.
	env, err := piModelInvokeEnvironment(installed, ModelInvokeRequest{
		Model:             "localmodels-lib-qwen/qwen3.5",
		InferencePriority: " BACKGROUND ",
	}, scratch)
	if err != nil {
		t.Fatal(err)
	}
	if env[native.PiSkydivePriorityEnvKey] != native.SkydivePriorityBackground {
		t.Fatalf("managed Kit env priority = %q, want background", env[native.PiSkydivePriorityEnvKey])
	}
	if _, leaked := env["linger_pi_skydive_priority"]; leaked {
		t.Fatalf("lowercase ambient priority key leaked: %#v", env)
	}

	// Remote Kit is treated identically to local Kits.
	remoteEnv, err := piModelInvokeEnvironment(installed, ModelInvokeRequest{
		Model:             "localmodels-lib-remote.0123456789abcdef01234567/qwen4",
		InferencePriority: native.SkydivePriorityForeground,
	}, scratch)
	if err != nil {
		t.Fatal(err)
	}
	if remoteEnv[native.PiSkydivePriorityEnvKey] != native.SkydivePriorityForeground {
		t.Fatalf("remote Kit env priority = %q, want foreground", remoteEnv[native.PiSkydivePriorityEnvKey])
	}

	// BYOK strips any ambient priority key and never injects X-Skydive-Priority.
	byokEnv, err := piModelInvokeEnvironment(installed, ModelInvokeRequest{
		Model:             "localmodels-byok/demo",
		InferencePriority: native.SkydivePriorityBackground,
	}, scratch)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := byokEnv[native.PiSkydivePriorityEnvKey]; ok {
		t.Fatalf("BYOK should not receive priority env, got %#v", byokEnv)
	}
	if _, ok := byokEnv["linger_pi_skydive_priority"]; ok {
		t.Fatalf("BYOK should strip ambient priority env, got %#v", byokEnv)
	}
}

func TestExecutorStartSkydivePriorityPropagation(t *testing.T) {
	home := t.TempDir()
	agentDir := filepath.Join(home, ".pi", "agent")
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		t.Fatal(err)
	}

	runStart := func(t *testing.T, opKind, model, defaultModel, priority string) map[string]string {
		t.Helper()
		var captured native.Profile
		exec := Executor{
			RuntimeHomeRoot: t.TempDir(),
			NewBackend: func(_ string, profile native.Profile) (native.Runtime, error) {
				captured = profile
				events := make(chan native.Event)
				outcome := make(chan native.Outcome, 1)
				close(events)
				outcome <- native.Outcome{Status: "completed"}
				close(outcome)
				return fakeBackend{session: &native.Run{Events: events, Outcome: outcome}}, nil
			},
		}
		execution, err := exec.Start(t.Context(), OperationSpec{
			OperationKind:     opKind,
			Provider:          "pi",
			ExecutablePath:    "/bin/pi",
			WorkingDirectory:  t.TempDir(),
			Model:             model,
			DefaultModel:      defaultModel,
			InferencePriority: priority,
			Environment: map[string]string{
				"HOME":                       home,
				"PI_CODING_AGENT_DIR":        agentDir,
				"linger_pi_skydive_priority": native.SkydivePriorityForeground,
			},
			TaskID:       "task-priority",
			TenantID:     "tenant-1",
			OwnerActorID: "owner-1",
			AgentID:      "agent-1",
			ScopeID:      "scope-1",
		}, func(context.Context, protocol.Event) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		if res := <-execution.Result; res.Status != "completed" {
			t.Fatalf("result = %+v", res)
		}
		return captured.Env
	}

	for _, tc := range []struct {
		name         string
		opKind       string
		model        string
		defaultModel string
		priority     string
		want         string
	}{
		{
			name:     "run_start_local_kit",
			opKind:   "run.start",
			model:    "localmodels-lib-qwen/qwen3.5",
			priority: " BACKGROUND ",
			want:     native.SkydivePriorityBackground,
		},
		{
			name:         "run_start_default_sentinel_falls_back_to_default_model",
			opKind:       "run.start",
			model:        "default",
			defaultModel: "localmodels-lib-remote.0123456789abcdef01234567/qwen4",
			priority:     native.SkydivePriorityForeground,
			want:         native.SkydivePriorityForeground,
		},
		{
			name:         "provider_prepare_pi_default_matches_run_start",
			opKind:       operationProviderPrepareKind,
			model:        "pi-default",
			defaultModel: "localmodels-lib-qwen/qwen3.5",
			priority:     native.SkydivePriorityBackground,
			want:         native.SkydivePriorityBackground,
		},
		{
			name:     "byok_excluded_and_ambient_stripped",
			opKind:   "run.start",
			model:    "localmodels-byok/demo",
			priority: native.SkydivePriorityBackground,
			want:     "",
		},
		{
			name:     "other_operation_kind_stripped",
			opKind:   "run.steer",
			model:    "localmodels-lib-qwen/qwen3.5",
			priority: native.SkydivePriorityBackground,
			want:     "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := runStart(t, tc.opKind, tc.model, tc.defaultModel, tc.priority)
			if got := env[native.PiSkydivePriorityEnvKey]; got != tc.want {
				t.Fatalf("env[%s] = %q, want %q", native.PiSkydivePriorityEnvKey, got, tc.want)
			}
			if _, leaked := env["linger_pi_skydive_priority"]; leaked {
				t.Fatalf("ambient lowercase key leaked: %#v", env)
			}
		})
	}
}

func TestInvokePiModelAttachesHeaderOnlyPriorityExtension(t *testing.T) {
	fakeBin := buildAntigravityFakeBinary(t)
	home := t.TempDir()
	agentDir := filepath.Join(home, ".pi", "agent")
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "models.json"), []byte(`{"providers":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	recordPath := filepath.Join(t.TempDir(), "one-shot.jsonl")
	invoker := ModelInvoker{
		TempBase:      t.TempDir(),
		StableWorkDir: filepath.Join(t.TempDir(), "stable-work"),
		Lookup: func(_ context.Context, runtimeType string) (ModelInvokeRuntime, bool, error) {
			return ModelInvokeRuntime{
				ExecutablePath: fakeBin,
				Version:        "1.5.2",
				Environment: map[string]string{
					"HOME":                         home,
					"PI_CODING_AGENT_DIR":          agentDir,
					"PATH":                         os.Getenv("PATH"),
					"NATIVE_TEST_FIXTURE":          "pi-model-session",
					"PI_MODEL_SESSION_FAKE_RECORD": recordPath,
				},
			}, runtimeType == "pi", nil
		},
	}

	res := invoker.Invoke(t.Context(), ModelInvokeRequest{
		RuntimeType:       "pi",
		Model:             "localmodels-lib-qwen/qwen3.5",
		Mode:              ModelInvokeText,
		ReasoningEffort:   "low",
		Instructions:      "Summarize.",
		Input:             "Hello",
		Timeout:           30 * time.Second,
		InferencePriority: native.SkydivePriorityBackground,
	})
	if res.Outcome != ModelInvokeCompleted {
		t.Fatalf("Invoke outcome = %+v", res)
	}
	raw, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	firstLine, _, _ := strings.Cut(strings.TrimSpace(string(raw)), "\n")
	var rec map[string]any
	if err := json.Unmarshal([]byte(firstLine), &rec); err != nil {
		t.Fatalf("unmarshal record: %v\n%s", err, raw)
	}
	if rec["hasExtension"] != true {
		t.Fatalf("expected header-only extension for plain-text managed Kit invoke, got %#v", rec)
	}
	if rec["skydivePriority"] != native.SkydivePriorityBackground {
		t.Fatalf("skydivePriority = %v, want background", rec["skydivePriority"])
	}
}
