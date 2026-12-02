package native

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/harnessdescriptor"
)

type recordedCustomACPFrame struct {
	Method string          `json:"method"`
	HasID  bool            `json:"hasId"`
	ID     json.RawMessage `json:"id"`
	Params map[string]any  `json:"params"`
}

type customACPMeta struct {
	Args []string          `json:"args"`
	Cwd  string            `json:"cwd"`
	Env  map[string]string `json:"env"`
	PID  int               `json:"pid"`
}

func readCustomACPRecord(t *testing.T, path string) []recordedCustomACPFrame {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var frames []recordedCustomACPFrame
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		var frame recordedCustomACPFrame
		if err := json.Unmarshal(scanner.Bytes(), &frame); err != nil {
			t.Fatalf("decode recorded frame: %v", err)
		}
		frames = append(frames, frame)
	}
	return frames
}

func readCustomACPMeta(t *testing.T, path string) customACPMeta {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var meta customACPMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		t.Fatalf("decode meta: %v", err)
	}
	return meta
}

func waitForFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", path)
}

func TestCustomACPRegistrySupportsAndOpen(t *testing.T) {
	desc := harnessdescriptor.Descriptor{
		ID:       "test-opencode",
		Name:     "Test OpenCode",
		Protocol: harnessdescriptor.ProtocolACP,
		Command:  "opencode",
		Args:     []string{"acp"},
	}
	if Supports(desc.ID) {
		t.Fatalf("Supports(%q) = true before registration", desc.ID)
	}
	if err := RegisterCustomHarness(desc); err != nil {
		t.Fatalf("RegisterCustomHarness failed: %v", err)
	}
	t.Cleanup(func() { UnregisterCustomHarness(desc.ID) })

	if !Supports(desc.ID) {
		t.Fatalf("Supports(%q) = false after registration", desc.ID)
	}
	rt, err := Open(desc.ID, Profile{Program: "/bin/true"})
	if err != nil || rt == nil {
		t.Fatalf("Open(%q) = (%v, %v), want non-nil runtime", desc.ID, rt, err)
	}

	// Built-in collision must be refused.
	if err := RegisterCustomHarness(harnessdescriptor.Descriptor{
		ID:       "claude",
		Name:     "Claude Override",
		Protocol: harnessdescriptor.ProtocolACP,
		Command:  "claude",
	}); err == nil {
		t.Fatal("expected error registering built-in id")
	}

	UnregisterCustomHarness(desc.ID)
	if Supports(desc.ID) {
		t.Fatalf("Supports(%q) = true after unregister", desc.ID)
	}
}

func TestCustomACPRuntimeFullTurnConfigOptionsAndNoAntigravityFlags(t *testing.T) {
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	recordPath := filepath.Join(t.TempDir(), "record.jsonl")
	metaPath := filepath.Join(t.TempDir(), "meta.json")

	desc := harnessdescriptor.Descriptor{
		ID:       "opencode-turn",
		Name:     "OpenCode Turn",
		Protocol: harnessdescriptor.ProtocolACP,
		Command:  program,
		Args:     []string{"acp", "--custom-flag"},
		Env: map[string]string{
			"OPENCODE_CUSTOM_FLAG": "enabled",
		},
		Quirks: harnessdescriptor.Quirks{
			CancelAsNotification:  true,
			ModelConfigOption:     "model_selector",
			ModeConfigOption:      "agent_mode",
			Mode:                  "code",
			ReasoningConfigOption: "effort_level",
		},
	}
	if err := RegisterCustomHarness(desc); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { UnregisterCustomHarness(desc.ID) })

	rt, err := Open(desc.ID, Profile{
		Program: program,
		Env: map[string]string{
			"HOME":                 dir,
			customACPFakeEnv:       "turn",
			customACPFakeRecordEnv: recordPath,
			customACPFakeMetaEnv:   metaPath,
			"USER_VAR":             "kept",
			"LINGER_SECRET":        "must-not-leak",
			"TEAMHUB_TOKEN":        "must-not-leak",
			"CODEX_HOME":           "/tmp/codex-secret",
			"CLAUDE_CONFIG_DIR":    "/tmp/claude-secret",
			"PI_CODING_AGENT_DIR":  "/tmp/pi-secret",
			"CLAUDECODE":           "1",
		},
	})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	run, err := rt.Start(t.Context(), "list files", RunSpec{
		Dir:               dir,
		Model:             "anthropic/claude-sonnet-4",
		Effort:            "high",
		RuntimeHome:       filepath.Join(t.TempDir(), "should-not-become-gemini-dir"),
		ExposeTurnStarted: true,
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	events, outcome := drainAgy(t, run)
	if outcome.Status != statusCompleted || outcome.Output != "Found README.md" || outcome.SessionID != "custom-session-1" || !outcome.ExitConfirmed {
		t.Fatalf("unexpected outcome: %+v", outcome)
	}

	var kinds []EventKind
	for _, ev := range events {
		kinds = append(kinds, ev.Kind)
	}
	wantKinds := []EventKind{EventStatus, EventReasoning, EventPlan, EventToolCall, EventToolOutput, EventText, EventText}
	if !reflect.DeepEqual(kinds, wantKinds) {
		t.Fatalf("event kinds = %v, want %v", kinds, wantKinds)
	}

	meta := readCustomACPMeta(t, metaPath)
	if !reflect.DeepEqual(meta.Args, []string{"acp", "--custom-flag"}) {
		t.Fatalf("args = %v, want [acp --custom-flag] (must never pass Antigravity flags)", meta.Args)
	}
	for _, arg := range meta.Args {
		if strings.HasPrefix(arg, "--gemini-dir") || strings.HasPrefix(arg, "--log-file") || strings.HasPrefix(arg, "--add-dir") {
			t.Fatalf("Antigravity-specific flag leaked into custom ACP args: %v", meta.Args)
		}
	}
	if meta.Env["OPENCODE_CUSTOM_FLAG"] != "enabled" || meta.Env["USER_VAR"] != "kept" {
		t.Fatalf("missing expected env vars: custom=%q user=%q", meta.Env["OPENCODE_CUSTOM_FLAG"], meta.Env["USER_VAR"])
	}
	for _, forbidden := range []string{"LINGER_SECRET", "TEAMHUB_TOKEN", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "PI_CODING_AGENT_DIR", "CLAUDECODE"} {
		if _, leaked := meta.Env[forbidden]; leaked {
			t.Fatalf("forbidden env %s leaked into custom ACP process", forbidden)
		}
	}

	frames := readCustomACPRecord(t, recordPath)
	var configCalls []string
	for _, frame := range frames {
		if frame.Method == "session/new" {
			if _, hasMeta := frame.Params["_meta"]; hasMeta {
				t.Fatalf("Antigravity _meta leaked into custom session/new: %+v", frame.Params)
			}
		}
		if frame.Method == "session/set_config_option" {
			configCalls = append(configCalls, frame.Params["configId"].(string)+"="+frame.Params["value"].(string))
		}
	}
	wantConfig := []string{"agent_mode=code", "model_selector=anthropic/claude-sonnet-4", "effort_level=high"}
	if !reflect.DeepEqual(configCalls, wantConfig) {
		t.Fatalf("session/set_config_option calls = %v, want %v", configCalls, wantConfig)
	}
}

func TestCustomACPCancelAsNotificationQuirk(t *testing.T) {
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	recordPath := filepath.Join(t.TempDir(), "record.jsonl")
	pidPath := filepath.Join(t.TempDir(), "pid.txt")
	gatePath := filepath.Join(t.TempDir(), "gate")

	desc := harnessdescriptor.Descriptor{
		ID:       "opencode-cancel-notif",
		Name:     "OpenCode Cancel Notif",
		Protocol: harnessdescriptor.ProtocolACP,
		Command:  program,
		Args:     []string{"acp"},
		Quirks: harnessdescriptor.Quirks{
			CancelAsNotification: true,
		},
	}
	rt, err := Open(desc.ID, Profile{
		Program:       program,
		CustomHarness: &desc,
		Env: map[string]string{
			"HOME":                 dir,
			customACPFakeEnv:       "cancel-notification-only",
			customACPFakeRecordEnv: recordPath,
			customACPFakePIDEnv:    pidPath,
			customACPFakeGateEnv:   gatePath,
		},
	})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	runCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	run, err := rt.Start(runCtx, "long task", RunSpec{Dir: dir})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	waitForFile(t, gatePath+".started", 5*time.Second)
	cancel()

	_, outcome := drainAgy(t, run)
	if outcome.Status != statusAborted || !outcome.ExitConfirmed {
		t.Fatalf("unexpected cancel outcome: %+v", outcome)
	}

	frames := readCustomACPRecord(t, recordPath)
	sawCancel := false
	for _, frame := range frames {
		if frame.Method == "session/cancel" {
			sawCancel = true
			if frame.HasID {
				t.Fatalf("session/cancel MUST be sent as JSON-RPC notification without id when cancelAsNotification=true, got id=%s", string(frame.ID))
			}
			if frame.Params["sessionId"] != "custom-session-1" {
				t.Fatalf("unexpected session/cancel params: %+v", frame.Params)
			}
		}
	}
	if !sawCancel {
		t.Fatalf("expected session/cancel notification to be sent; frames=%+v", frames)
	}

	pidBytes, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
	waitForPIDGone(t, pid, 5*time.Second)
}

func TestCustomACPCancelAsRequestWhenQuirkDisabled(t *testing.T) {
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	recordPath := filepath.Join(t.TempDir(), "record.jsonl")
	gatePath := filepath.Join(t.TempDir(), "gate")

	desc := harnessdescriptor.Descriptor{
		ID:       "custom-cancel-req",
		Name:     "Custom Cancel Request",
		Protocol: harnessdescriptor.ProtocolACP,
		Command:  program,
		Args:     []string{"acp"},
		Quirks: harnessdescriptor.Quirks{
			CancelAsNotification: false,
		},
	}
	rt, err := Open(desc.ID, Profile{
		Program:       program,
		CustomHarness: &desc,
		Env: map[string]string{
			"HOME":                 dir,
			customACPFakeEnv:       "cancel-request",
			customACPFakeRecordEnv: recordPath,
			customACPFakeGateEnv:   gatePath,
		},
	})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	runCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	run, err := rt.Start(runCtx, "long task", RunSpec{Dir: dir})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	waitForFile(t, gatePath+".started", 5*time.Second)
	cancel()

	_, outcome := drainAgy(t, run)
	if outcome.Status != statusAborted || !outcome.ExitConfirmed {
		t.Fatalf("unexpected cancel outcome: %+v", outcome)
	}
	frames := readCustomACPRecord(t, recordPath)
	sawCancel := false
	for _, frame := range frames {
		if frame.Method == "session/cancel" {
			sawCancel = true
			if !frame.HasID {
				t.Fatal("expected session/cancel JSON-RPC request with id when cancelAsNotification=false")
			}
		}
	}
	if !sawCancel {
		t.Fatalf("expected session/cancel request; frames=%+v", frames)
	}
}

func TestCustomACPReapsHangingProcessOnCancel(t *testing.T) {
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	pidPath := filepath.Join(t.TempDir(), "pid.txt")
	gatePath := filepath.Join(t.TempDir(), "gate")

	desc := harnessdescriptor.Descriptor{
		ID:       "custom-hang",
		Name:     "Custom Hang",
		Protocol: harnessdescriptor.ProtocolACP,
		Command:  program,
		Args:     []string{"acp"},
		Quirks:   harnessdescriptor.Quirks{CancelAsNotification: true},
	}
	rt, err := Open(desc.ID, Profile{
		Program:       program,
		CustomHarness: &desc,
		Env: map[string]string{
			"HOME":               dir,
			customACPFakeEnv:     "cancel-hang",
			customACPFakePIDEnv:  pidPath,
			customACPFakeGateEnv: gatePath,
		},
	})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	runCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	run, err := rt.Start(runCtx, "hang", RunSpec{Dir: dir})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	waitForFile(t, gatePath+".started", 5*time.Second)
	cancel()

	_, outcome := drainAgy(t, run)
	if outcome.Status != statusAborted || !outcome.ExitConfirmed {
		t.Fatalf("unexpected outcome for hanging child: %+v", outcome)
	}
	pidBytes, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
	waitForPIDGone(t, pid, 5*time.Second)
}

func TestCustomACPAuthAndModelErrorsAndUsage(t *testing.T) {
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()

	t.Run("auth required", func(t *testing.T) {
		desc := harnessdescriptor.Descriptor{ID: "custom-auth", Name: "Custom Auth", Protocol: harnessdescriptor.ProtocolACP, Command: program}
		rt, err := Open(desc.ID, Profile{Program: program, CustomHarness: &desc, Env: map[string]string{"HOME": dir, customACPFakeEnv: "auth-required"}})
		if err != nil {
			t.Fatal(err)
		}
		run, err := rt.Start(t.Context(), "hi", RunSpec{Dir: dir})
		if err != nil {
			t.Fatal(err)
		}
		_, outcome := drainAgy(t, run)
		if outcome.Status != statusFailed || outcome.FailureCode != "authentication_required" || !outcome.ExitConfirmed {
			t.Fatalf("unexpected auth outcome: %+v", outcome)
		}
	})

	t.Run("model not offered", func(t *testing.T) {
		desc := harnessdescriptor.Descriptor{ID: "custom-model", Name: "Custom Model", Protocol: harnessdescriptor.ProtocolACP, Command: program}
		rt, err := Open(desc.ID, Profile{Program: program, CustomHarness: &desc, Env: map[string]string{"HOME": dir, customACPFakeEnv: "model-not-offered"}})
		if err != nil {
			t.Fatal(err)
		}
		run, err := rt.Start(t.Context(), "hi", RunSpec{Dir: dir, Model: "bad-model"})
		if err != nil {
			t.Fatal(err)
		}
		_, outcome := drainAgy(t, run)
		if outcome.Status != statusFailed || outcome.FailureCode != "model_not_offered" || !outcome.ExitConfirmed {
			t.Fatalf("unexpected model outcome: %+v", outcome)
		}
	})

	t.Run("optional usage recorded when present", func(t *testing.T) {
		desc := harnessdescriptor.Descriptor{ID: "custom-usage", Name: "Custom Usage", Protocol: harnessdescriptor.ProtocolACP, Command: program}
		rt, err := Open(desc.ID, Profile{Program: program, CustomHarness: &desc, Env: map[string]string{"HOME": dir, customACPFakeEnv: "turn-with-usage"}})
		if err != nil {
			t.Fatal(err)
		}
		run, err := rt.Start(t.Context(), "hi", RunSpec{Dir: dir, Model: "openai/gpt-5"})
		if err != nil {
			t.Fatal(err)
		}
		_, outcome := drainAgy(t, run)
		if outcome.Status != statusCompleted || outcome.Output != "Hello with usage" {
			t.Fatalf("unexpected usage outcome: %+v", outcome)
		}
		if got := outcome.Usage["openai/gpt-5"]; got != (TokenCount{Input: 7, Output: 7, CacheRead: 3, Reasoning: 2}) {
			t.Fatalf("usage = %+v", outcome.Usage)
		}
	})
}

func TestProbeCustomACPSuccessBadProtocolAndTimeoutReapsProcess(t *testing.T) {
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	desc := harnessdescriptor.Descriptor{
		ID:       "probe-opencode",
		Name:     "Probe OpenCode",
		Protocol: harnessdescriptor.ProtocolACP,
		Command:  program,
		Args:     []string{"acp"},
	}

	probe, err := ProbeCustomACP(t.Context(), desc, program, map[string]string{"HOME": dir, customACPFakeEnv: "turn"})
	if err != nil {
		t.Fatalf("ProbeCustomACP failed: %v", err)
	}
	if probe.AgentName != "FakeOpenCode" || probe.AgentVersion != "1.2.3" {
		t.Fatalf("unexpected probe: %+v", probe)
	}

	if _, err := ProbeCustomACP(t.Context(), desc, program, map[string]string{"HOME": dir, customACPFakeEnv: "bad-protocol"}); err == nil {
		t.Fatal("expected error on incompatible protocolVersion")
	}

	pidPath := filepath.Join(t.TempDir(), "hang-pid.txt")
	timeoutCtx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := ProbeCustomACP(timeoutCtx, desc, program, map[string]string{"HOME": dir, customACPFakeEnv: "init-hang", customACPFakePIDEnv: pidPath}); err == nil {
		t.Fatal("expected timeout error on hanging initialize")
	}
	if pidBytes, readErr := os.ReadFile(pidPath); readErr == nil {
		pid, _ := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
		waitForPIDGone(t, pid, 5*time.Second)
	}
}
