package native

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	stdACPFakeEnv       = "NATIVE_STD_ACP_FAKE"
	stdACPFakeRecordEnv = "STD_ACP_FAKE_RECORD"
	stdACPFakePIDEnv    = "STD_ACP_FAKE_PID"
)

func init() {
	if mode := os.Getenv(stdACPFakeEnv); mode != "" {
		os.Exit(runStdACPFake(mode, os.Args[1:]))
	}
}

func readACPRequests(t *testing.T, record string) map[string][]map[string]any {
	t.Helper()
	file, err := os.Open(record)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	out := map[string][]map[string]any{}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		var frame map[string]any
		if json.Unmarshal(scanner.Bytes(), &frame) != nil {
			t.Fatalf("recorded frame is not JSON: %s", scanner.Text())
		}
		method, _ := frame["method"].(string)
		out[method] = append(out[method], frame)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func runStdACPFake(mode string, _ []string) int {
	if pidFile := os.Getenv(stdACPFakePIDEnv); pidFile != "" {
		_ = os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	}
	recordPath := os.Getenv(stdACPFakeRecordEnv)
	send := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		_, _ = os.Stdout.Write(append(b, '\n'))
	}

	currentModel := `["primary","quick"]`
	currentEffort := "high"
	optionsFor := func() []map[string]any {
		return []map[string]any{
			{
				"id":           "model",
				"name":         "Model",
				"category":     "model",
				"type":         "select",
				"currentValue": currentModel,
				"options": []map[string]any{
					{
						"group": "primary",
						"name":  "Primary",
						"options": []map[string]any{
							{"value": `["primary","quick"]`, "name": "Quick"},
							{"value": `["primary","pro"]`, "name": "Pro"},
						},
					},
				},
			},
			{
				"id":           "reasoning_effort",
				"name":         "Reasoning effort",
				"category":     "thought_level",
				"type":         "select",
				"currentValue": currentEffort,
				"options": []map[string]any{
					{"value": "off", "name": "Off"},
					{"value": "low", "name": "Low"},
					{"value": "high", "name": "High"},
					{"value": "max", "name": "Max"},
				},
			},
		}
	}

	if mode == "models" {
		currentModel = "alpha"
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(strings.TrimSpace(string(line))) == 0 {
			continue
		}
		var frame acpFrame
		if json.Unmarshal(line, &frame) != nil {
			continue
		}
		if recordPath != "" {
			f, err := os.OpenFile(recordPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
			if err == nil {
				_, _ = f.Write(append(line, '\n'))
				_ = f.Close()
			}
		}
		if mode == "load" {
			switch frame.Method {
			case "initialize":
				send(map[string]any{"jsonrpc": "2.0", "id": frame.ID, "result": map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{"loadSession": true}}})
				continue
			case "session/load":
				send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
					"sessionId": "std-sess-1", "update": map[string]any{"sessionUpdate": "user_message_chunk"},
				}})
				send(map[string]any{"jsonrpc": "2.0", "id": frame.ID, "result": map[string]any{}})
				continue
			}
		}
		if mode == "silent-session" && frame.Method == "session/new" {
			continue
		}
		if mode == "minimal" {
			switch frame.Method {
			case "initialize":
				send(map[string]any{"jsonrpc": "2.0", "id": frame.ID, "result": map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{}}})
				continue
			case "session/new":
				send(map[string]any{"jsonrpc": "2.0", "id": frame.ID, "result": map[string]any{"sessionId": "std-sess-1"}})
				continue
			}
		}
		if mode == "models" {
			switch frame.Method {
			case "session/new", "session/resume":
				send(map[string]any{"jsonrpc": "2.0", "id": frame.ID, "result": map[string]any{"sessionId": "std-sess-1", "models": map[string]any{"currentModelId": currentModel, "availableModels": []map[string]string{{"modelId": "alpha", "name": "Alpha"}, {"modelId": "beta", "name": "Beta"}}}}})
				continue
			case "session/set_model":
				var change struct {
					SessionID string `json:"sessionId"`
					ModelID   string `json:"modelId"`
				}
				if json.Unmarshal(frame.Params, &change) != nil || change.SessionID != "std-sess-1" || change.ModelID == currentModel || (change.ModelID != "alpha" && change.ModelID != "beta") {
					send(map[string]any{"jsonrpc": "2.0", "id": frame.ID, "error": map[string]any{"code": -32602, "message": "redundant or invalid model change"}})
				} else {
					currentModel = change.ModelID
					send(map[string]any{"jsonrpc": "2.0", "id": frame.ID, "result": map[string]any{}})
				}
				continue
			case "session/set_config_option":
				send(map[string]any{"jsonrpc": "2.0", "id": frame.ID, "error": map[string]any{"code": -32601, "message": "no config options"}})
				continue
			}
		}
		switch frame.Method {
		case "initialize":
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      frame.ID,
				"result": map[string]any{
					"protocolVersion": 1,
					"agentInfo":       map[string]any{"name": "fake-sample-acp", "version": "0.2.2"},
					"agentCapabilities": map[string]any{
						"mcpCapabilities":     map[string]any{"http": true},
						"sessionCapabilities": map[string]any{"close": map[string]any{}, "list": map[string]any{}, "resume": map[string]any{}},
					},
					"authMethods": []any{},
				},
			})
		case "session/new":
			if mode == "auth-required" {
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      frame.ID,
					"error":   map[string]any{"code": acpAuthRequired, "message": "Authentication required"},
				})
				continue
			}
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      frame.ID,
				"result": map[string]any{
					"sessionId":     "std-sess-1",
					"configOptions": optionsFor(),
				},
			})
			send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": "std-sess-1",
					"update": map[string]any{
						"sessionUpdate": "usage_update",
						"used":          100,
						"size":          1048576,
					},
				},
			})
		case "session/resume":
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      frame.ID,
				"result": map[string]any{
					"configOptions": optionsFor(),
				},
			})
		case "session/set_config_option":
			var req struct {
				ConfigID string `json:"configId"`
				Value    string `json:"value"`
			}
			_ = json.Unmarshal(frame.Params, &req)
			switch req.ConfigID {
			case "model":
				if req.Value != `["primary","quick"]` && req.Value != `["primary","pro"]` {
					send(map[string]any{
						"jsonrpc": "2.0",
						"id":      frame.ID,
						"error":   map[string]any{"code": -32602, "message": "unknown model option: " + req.Value},
					})
					continue
				}
				currentModel = req.Value
			case "reasoning_effort":
				if !slices.Contains([]string{"off", "low", "high", "max"}, req.Value) {
					send(map[string]any{
						"jsonrpc": "2.0",
						"id":      frame.ID,
						"error":   map[string]any{"code": -32602, "message": "unknown reasoning effort: " + req.Value},
					})
					continue
				}
				currentEffort = req.Value
			default:
				send(map[string]any{
					"jsonrpc": "2.0",
					"id":      frame.ID,
					"error":   map[string]any{"code": -32602, "message": "unknown configId: " + req.Value},
				})
				continue
			}
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      frame.ID,
				"result":  map[string]any{"configOptions": optionsFor()},
			})
		case "session/prompt":
			if mode == "send-cli" {
				send(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": "std-sess-1",
						"update": map[string]any{
							"sessionUpdate": "tool_call",
							"toolCallId":    "tc-1",
							"title":         "bash",
							"kind":          "other",
							"status":        "in_progress",
							"rawInput":      map[string]any{"command": "teamhub message send --message-file -"},
						},
					},
				})
				send(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": "std-sess-1",
						"update": map[string]any{
							"sessionUpdate": "tool_call_update",
							"toolCallId":    "tc-1",
							"status":        "completed",
							"content": []map[string]any{
								{"type": "content", "content": map[string]any{"type": "text", "text": `{"message_id":"m1"}`}},
							},
						},
					},
				})
			}
			send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": "std-sess-1",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"messageId":     "msg-1",
						"content":       map[string]any{"type": "text", "text": "Ack:" + currentModel + ":" + currentEffort},
					},
				},
			})
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      frame.ID,
				"result": map[string]any{
					"stopReason": "end_turn",
					"usage":      map[string]any{"inputTokens": 42, "outputTokens": 7},
				},
			})
		case "session/close":
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      frame.ID,
				"result":  map[string]any{},
			})
		}
	}
	return 0
}

func TestCatalogFromACPSessionPreservesGroupedRoutesAndEffortAliases(t *testing.T) {
	var session acpSession
	raw := `{
		"sessionId": "s1",
		"configOptions": [
			{
				"id": "model",
				"category": "model",
				"currentValue": "[\"primary\",\"fast\"]",
				"options": [
					{
						"group": "primary",
						"name": "Primary",
						"options": [
							{"value": "[\"primary\",\"fast\"]", "name": "fast"},
							{"value": "[\"primary\",\"quick\"]", "name": "Quick"},
							{"value": "[\"primary\",\"pro\"]", "name": "Pro"}
						]
					},
					{
						"group": "custom-gw",
						"name": "Custom",
						"options": [
							{"value": "[\"custom-gw\",\"pro\"]", "name": "Gateway Pro"}
						]
					}
				]
			},
			{
				"id": "reasoning_effort",
				"category": "thought_level",
				"currentValue": "high",
				"options": [
					{"value": "", "name": "Provider default"},
					{"value": "off", "name": "Off"},
					{"value": "low", "name": "Low"},
					{"value": "high", "name": "High"},
					{"value": "max", "name": "Max"}
				]
			}
		]
	}`
	if err := json.Unmarshal([]byte(raw), &session); err != nil {
		t.Fatal(err)
	}

	catalog := CatalogFromACPSession(session, "sample", map[string]int{`["primary","quick"]`: 1048576, "pro": 4096})
	if len(catalog.Models) != 4 || !catalog.Models[0].Default || catalog.Models[1].ContextWindow != 1048576 {
		t.Fatalf("catalog = %+v", catalog.Models)
	}
	// Change the default route between discovery and execution.
	session.ConfigOptions[0].CurrentValue = `["custom-gw","pro"]`
	for i, want := range []string{`["primary","pro"]`, `["custom-gw","pro"]`} {
		option := catalog.Models[i+2]
		if option.ContextWindow != 0 {
			t.Fatal("inherited a window from a different route")
		}
		if _, got := acpResolveConfigMutation(session.ConfigOptions, "model", option.ID); got != want || option.ID != want {
			t.Fatalf("route %q selected %q, want %q", option.ID, got, want)
		}
	}
	if got := acpConfigValue(session.ConfigOptions, "model"); got != catalog.Models[3].ID {
		t.Fatalf("default route = %q", got)
	}
	effort := catalog.Models[0].Effort
	if effort == nil || effort.Default != "high" {
		t.Fatalf("effort = %+v, want default high", effort)
	}
	var gotEfforts []string
	for _, opt := range effort.Options {
		gotEfforts = append(gotEfforts, opt.Value)
	}
	wantEfforts := []string{"none", "low", "high", "max"}
	if !slices.Equal(gotEfforts, wantEfforts) {
		t.Fatalf("efforts = %v, want %v", gotEfforts, wantEfforts)
	}

	for _, unknown := range []string{"pro", "quick", `["removed","quick"]`} {
		if got := session.modelRoute(unknown); got != "" {
			t.Fatalf("unadvertised model %q resolved to %q", unknown, got)
		}
	}
	cfgID, wireEffort := acpResolveConfigMutation(session.ConfigOptions, "thought_level", "none")
	if cfgID != "reasoning_effort" || wireEffort != "off" {
		t.Fatalf("resolved effort = (%q, %q), want (reasoning_effort, off)", cfgID, wireEffort)
	}
}

func TestProbeACPCatalogAndUnifiedStandardDialectLifecycle(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("probe_auth_required", func(t *testing.T) {
		inv := profileInvocation(exe, nil, map[string]string{stdACPFakeEnv: "auth-required"})
		probe, err := ProbeACPCatalog(t.Context(), inv, ACPProbeOptions{
			ProviderID:  "sample",
			DisplayName: "Example Harness",
			Args:        []string{"--profile", "acp"},
			TempBase:    t.TempDir(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if !probe.AuthenticationRequired || len(probe.Models.Models) != 0 {
			t.Fatalf("probe = %+v, want AuthenticationRequired", probe)
		}
	})

	t.Run("probe_catalog_and_close_session", func(t *testing.T) {
		recordFile := filepath.Join(t.TempDir(), "probe.jsonl")
		inv := profileInvocation(exe, nil, map[string]string{
			stdACPFakeEnv:       "ready",
			stdACPFakeRecordEnv: recordFile,
		})
		probe, err := ProbeACPCatalog(t.Context(), inv, ACPProbeOptions{
			ProviderID:  "sample",
			DisplayName: "Example Harness",
			Args:        []string{"--profile", "acp"},
			TempBase:    t.TempDir(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if probe.AuthenticationRequired || len(probe.Models.Models) != 2 {
			t.Fatalf("probe = %+v, want 2 models", probe)
		}
		if probe.Models.Models[0].ContextWindow != 1048576 {
			t.Fatalf("context window = %d, want 1048576", probe.Models.Models[0].ContextWindow)
		}
		recorded, _ := os.ReadFile(recordFile)
		if !strings.Contains(string(recorded), `"session/close"`) {
			t.Fatalf("probe did not close temporary session: %s", recorded)
		}
	})

	t.Run("resident_reuse_and_tuple_selection", func(t *testing.T) {
		table := newResidentTable[*acpProcess]("acp-test")
		withResidentCap(t, table, DefaultResidentCap)
		t.Cleanup(func() {
			_, _ = table.invalidateAll("test_cleanup", nil)
		})

		dialect := &acpDialect{
			ID:          "sample",
			DisplayName: "Example Harness",
			Residents:   table,
			ResolveProgram: func(p Profile) (string, error) {
				return p.Program, nil
			},
			PrepareLaunch: func(_ RunSpec, _ Profile) ([]string, acpHooks, string, string, string, error) {
				return []string{"--profile", "acp"}, nil, "", "", "", nil
			},
		}

		workDir := t.TempDir()
		recordFile := filepath.Join(t.TempDir(), "run.jsonl")
		pidFile := filepath.Join(t.TempDir(), "pid.txt")
		profile := Profile{
			Program:    exe,
			ContextKey: "ctx-std-acp",
			AgentID:    "agent-1",
			Env: map[string]string{
				stdACPFakeEnv:       "send-cli",
				stdACPFakeRecordEnv: recordFile,
				stdACPFakePIDEnv:    pidFile,
			},
		}
		rt := newACPRuntime(profile, dialect)

		run1, err := rt.Start(t.Context(), "Hello Room", RunSpec{
			Dir:          workDir,
			Model:        `["primary","pro"]`,
			Effort:       "none",
			SystemPrompt: "Use teamhub message send.",
		})
		if err != nil {
			t.Fatal(err)
		}
		_, out1 := drainAgy(t, run1)
		if out1.Status != statusCompleted || out1.SessionID != "std-sess-1" {
			t.Fatalf("turn1 outcome = %+v", out1)
		}
		if out1.Output != `Ack:["primary","pro"]:off` {
			t.Fatalf("turn1 output = %q", out1.Output)
		}
		pid1Bytes, _ := os.ReadFile(pidFile)

		// Second turn on the parked resident switches back to quick
		// and omits the unchanged instructions.
		run2, err := rt.Start(t.Context(), "Follow up", RunSpec{
			Dir:          workDir,
			ResumeID:     out1.SessionID,
			Model:        `["primary","quick"]`,
			Effort:       "max",
			SystemPrompt: "Use teamhub message send.",
		})
		if err != nil {
			t.Fatal(err)
		}
		_, out2 := drainAgy(t, run2)
		if out2.Status != statusCompleted || out2.Output != `Ack:["primary","quick"]:max` {
			t.Fatalf("turn2 outcome = %+v", out2)
		}
		// A short model name and its full wire route identify one model.
		// Clearing effort restores the initial level without reselecting it.
		for _, step := range []struct {
			model, effort, wantSuffix string
			writes                    int
		}{
			{`["primary","quick"]`, "max", ":max", 4},
			{`["primary","quick"]`, "", ":high", 5},
			{"", "", ":high", 5},
		} {
			run, err := rt.Start(t.Context(), "Continue", RunSpec{
				Dir: workDir, ResumeID: out1.SessionID, Model: step.model,
				Effort: step.effort, SystemPrompt: "Use teamhub message send.",
			})
			if err != nil {
				t.Fatal(err)
			}
			_, out := drainAgy(t, run)
			if out.Status != statusCompleted || !strings.HasSuffix(out.Output, step.wantSuffix) {
				t.Fatalf("options %+v: %+v", step, out)
			}
			wire, err := os.ReadFile(recordFile)
			if err != nil || strings.Count(string(wire), "session/new") != 1 || strings.Count(string(wire), `"session/set_config_option"`) != step.writes {
				t.Fatalf("expected %d option writes, got %s (%v)", step.writes, wire, err)
			}
		}
		pid2Bytes, _ := os.ReadFile(pidFile)
		if string(pid1Bytes) != string(pid2Bytes) {
			t.Fatalf("expected resident PID reuse: pid1=%q pid2=%q", pid1Bytes, pid2Bytes)
		}

		recorded, _ := os.ReadFile(recordFile)
		if strings.Count(string(recorded), "Use teamhub message send.") != 1 {
			t.Fatalf("expected stable instructions only on initial prompt, got:\n%s", recorded)
		}
	})
}

func TestExternalACPInstructionsAcrossRecovery(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	withResidentCap(t, acpExternalResidents, DefaultResidentCap)
	for _, mode := range []string{"resume", "load", "prestart"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			record := filepath.Join(dir, "calls")
			const skills = "<plugin_skills>notes/SKILL.md</plugin_skills>"
			rt := newExternalACPRuntime(Profile{
				Program: exe, PluginID: mode, PluginArgs: []string{"acp"},
				ContextKey: dir, AgentID: "agent", PluginSkillPrompt: skills,
				Env: map[string]string{stdACPFakeEnv: mode, stdACPFakeRecordEnv: record},
			})
			stop := func() {
				if err := StopParkedExternalACPResidents(mode, "test_restart"); err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(stop)
			spec := RunSpec{Dir: dir, SystemPrompt: "original policy"}
			run := func() {
				t.Helper()
				r, err := rt.Start(t.Context(), "continue", spec)
				if err != nil {
					t.Fatal(err)
				}
				_, out := drainAgy(t, r)
				if out.Status != statusCompleted || out.SessionID != "std-sess-1" {
					t.Fatalf("turn failed: %+v", out)
				}
				spec.ResumeID = out.SessionID
			}
			run()
			stop()
			if mode == "prestart" {
				spec.PrepareOnly = true
				run()
				spec.PrepareOnly = false
			}
			spec.SystemPrompt = "current policy"
			run()
			run()
			spec.SystemPrompt = "updated policy"
			run()
			spec.SystemPrompt = ""
			base, developer := "base policy", "developer policy"
			spec.BaseInstructions, spec.DeveloperInstructions = &base, &developer
			run()

			requests := readACPRequests(t, record)
			recovery := "session/resume"
			if mode == "load" {
				recovery = "session/load"
			}
			if len(requests[recovery]) != 1 || len(requests["initialize"]) != 2 {
				t.Fatalf("unexpected session lifecycle: %v", requests)
			}
			prompts := requests["session/prompt"]
			want := []string{"original policy", "current policy", "", "updated policy", "base policy\n\ndeveloper policy"}
			if len(prompts) != len(want) {
				t.Fatalf("got %d prompts, want %d", len(prompts), len(want))
			}
			for i, policy := range want {
				blocks := prompts[i]["params"].(map[string]any)["prompt"].([]any)
				text := blocks[0].(map[string]any)["text"].(string)
				prefix := "<system_instructions>\n" + withPluginSkills(policy, skills)
				if !strings.HasPrefix(text, prefix) || strings.Count(text, skills) != 1 ||
					strings.Count(text, "<system_instructions>") != 1 || !strings.HasSuffix(text, "<user_message>\ncontinue\n</user_message>") ||
					(i > 0 && !strings.Contains(text, "Configured MCP servers for this turn: []")) {
					t.Errorf("turn %d: wanted %q and one current index, got %q", i, policy, text)
				}
			}
		})
	}
}

func TestExternalACPResumeUsesCurrentPluginIndex(t *testing.T) {
	for _, index := range []string{"<plugin_skills>new/notes/SKILL.md</plugin_skills>", ""} {
		spec := RunSpec{ResumeID: "existing", MCPServers: json.RawMessage(`{"mcpServers":{"notes":{"url":"http://localhost/private","headers":{"Authorization":"private"}}}}`)}
		formatted := acpExternalPrompt("next", spec, index)
		if !strings.Contains(formatted, `["notes"]`) || strings.Contains(formatted, "private") {
			t.Fatalf("unexpected server index: %q", formatted)
		}
		if !strings.Contains(formatted, "<plugin_skills>") || !strings.Contains(formatted, index) || !strings.Contains(formatted, "next") {
			t.Fatalf("incorrect resumed prompt: %q", formatted)
		}
	}
	cleared := acpExternalPrompt("next", RunSpec{ResumeID: "existing", SystemPrompt: "current policy"}, "")
	if !strings.Contains(cleared, "[]") || !strings.Contains(cleared, "No local plugin Skills") || !strings.Contains(cleared, "current policy") {
		t.Fatalf("missing revocation: %q", cleared)
	}
}

func TestACPModelListRunsCurrentAndSwitchesOnResume(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{stdACPFakeEnv: "models"}
	probe, err := ProbeACPCatalog(t.Context(), profileInvocation(exe, nil, env), ACPProbeOptions{ProviderID: "generic", DisplayName: "Generic", Args: []string{"acp"}, TempBase: t.TempDir()})
	if err != nil || len(probe.Models.Models) != 2 || !probe.Models.Models[0].Default {
		t.Fatal(probe, err)
	}
	dir := t.TempDir()
	rt := newExternalACPRuntime(Profile{Program: exe, PluginID: "generic", PluginArgs: []string{"acp"}, ContextKey: dir, AgentID: "agent-1", Env: env})
	t.Cleanup(func() { _ = StopParkedExternalACPResidents("generic", "test_cleanup") })
	var resume string
	for _, idx := range []int{0, 1, 0} {
		id := probe.Models.Models[idx].ID
		run, err := rt.Start(t.Context(), "hello", RunSpec{Dir: dir, Model: id, ResumeID: resume})
		if err != nil {
			t.Fatal(err)
		}
		_, out := drainAgy(t, run)
		if out.Status != statusCompleted || out.Output != "Ack:"+id+":high" {
			t.Fatalf("model %s: %+v", id, out)
		}
		resume = out.SessionID
	}
}

func TestACPMinimalSessionUsesDefaultAndRequestsHistoryRebuild(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	record := filepath.Join(dir, "calls")
	env := map[string]string{stdACPFakeEnv: "minimal", stdACPFakeRecordEnv: record}
	probe, err := ProbeACPCatalog(t.Context(), profileInvocation(exe, nil, env), ACPProbeOptions{ProviderID: "minimal", DisplayName: "Minimal", Args: []string{"acp"}, TempBase: dir})
	if err != nil || probe.AuthenticationRequired || len(probe.Models.Models) != 1 || probe.Models.Models[0].ID != externalDefaultModel {
		t.Fatal(probe, err)
	}
	rt := newExternalACPRuntime(Profile{Program: exe, PluginID: "minimal", PluginArgs: []string{"acp"}, ContextKey: dir, AgentID: "agent-1", Env: env})
	t.Cleanup(func() { _ = StopParkedExternalACPResidents("minimal", "test_cleanup") })
	var session string
	for i := range 3 {
		if i == 2 {
			if err := StopParkedExternalACPResidents("minimal", "restart"); err != nil {
				t.Fatal(err)
			}
		}
		run, err := rt.Start(t.Context(), "hello", RunSpec{Dir: dir, Model: probe.Models.Models[0].ID, ResumeID: session})
		if err != nil {
			t.Fatal(err)
		}
		_, out := drainAgy(t, run)
		if i < 2 && (out.Status != statusCompleted || out.SessionID == "") || i == 2 && (!out.ResumeRefused || out.FailureCode != "session_not_found") {
			t.Fatalf("turn %d: %+v", i, out)
		}
		session = out.SessionID
	}
	raw, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"session/load", "session/resume", "session/set_model", "session/set_config_option"} {
		if strings.Contains(string(raw), method) {
			t.Errorf("sent unsupported %s", method)
		}
	}
}

func TestACPCatalogTreatsModelRoutesAsOpaque(t *testing.T) {
	id := `["a","b"]`
	opt := acpConfigOption{Category: "model", CurrentValue: id, Options: []acpSelectChoice{{Name: "Small", Value: id}}}
	catalog := CatalogFromACPSession(acpSession{ConfigOptions: []acpConfigOption{opt}}, "generic", nil)
	if len(catalog.Models) != 1 || catalog.Models[0].Label != "Small" || catalog.Models[0].ID != id {
		t.Fatal(catalog)
	}
}

func TestExternalACPPluginSwitchRetiresIncompatibleResidents(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	withResidentCap(t, acpExternalResidents, DefaultResidentCap)
	dir := t.TempDir()
	p := Profile{Program: exe, PluginArgs: []string{"--profile", "acp"}, AgentID: "test", ContextKey: t.Name(), Env: map[string]string{stdACPFakeEnv: "ready"}}
	t.Cleanup(func() { _, _ = StopParkedResidentsForContext(p.ContextKey) })
	for _, id := range []string{"alpha", "beta"} {
		p.PluginID = id
		run, err := newExternalACPRuntime(p).Start(t.Context(), "", RunSpec{Dir: dir, PrepareOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		_, o := drainAgy(t, run)
		if o.Status != statusCompleted {
			t.Fatal(o)
		}
	}
	if err := StopParkedExternalACPResidents("alpha", "disabled"); err != nil {
		t.Fatal(err)
	}
	if !ContextHasParkedResident(p.ContextKey) {
		t.Fatal("wrong plugin retained")
	}
	if n, err := StopOtherParkedResidentsForContext("pi", p.ContextKey); err != nil || n != 1 || ContextHasParkedResident(p.ContextKey) {
		t.Fatalf("switch: %v %v", n, err)
	}
}

func TestExternalACPPrestartStopsWhenRevokedDuringStartup(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	withResidentCap(t, acpExternalResidents, DefaultResidentCap)
	launched := false
	p := Profile{
		Program: exe, PluginID: "alpha", PluginArgs: []string{"acp"}, AgentID: "test", ContextKey: t.Name(),
		Env: map[string]string{stdACPFakeEnv: "ready"},
		// The grant disappears as soon as the process launches.
		CheckPluginGrant: func(newProcess bool) bool {
			active := !launched
			launched = launched || newProcess
			return active
		},
	}
	t.Cleanup(func() { _, _ = StopParkedResidentsForContext(p.ContextKey) })
	if _, err := newExternalACPRuntime(p).Start(t.Context(), "", RunSpec{Dir: t.TempDir(), PrepareOnly: true}); err == nil || !launched {
		t.Fatalf("prepared a revoked plugin: launched=%t err=%v", launched, err)
	}
	if ContextHasParkedResident(p.ContextKey) {
		t.Fatal("a revoked plugin process stayed parked")
	}
}

func TestExternalACPRevokedAsTurnParks(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	withResidentCap(t, acpExternalResidents, DefaultResidentCap)
	launched, revoked := false, false
	p := Profile{Program: exe, PluginID: "example", PluginArgs: []string{"acp"}, AgentID: "test", ContextKey: t.Name(),
		Env: map[string]string{stdACPFakeEnv: "ready"},
		CheckPluginGrant: func(newProcess bool) bool {
			// Revoke between reading the grant and publishing the completed turn.
			active := !revoked
			if launched && active {
				revoked = true
				if err := StopParkedExternalACPResidents("example", "disabled"); err != nil {
					t.Error(err)
				}
			}
			launched = launched || newProcess
			return active
		},
	}
	t.Cleanup(func() { _, _ = StopParkedResidentsForContext(p.ContextKey) })
	run, err := newExternalACPRuntime(p).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	_, out := drainAgy(t, run)
	if !revoked || out.Status != statusCompleted || !out.ExitConfirmed || ContextHasParkedResident(p.ContextKey) {
		t.Fatalf("expected completed turn with retired process: revoked=%t outcome=%+v", revoked, out)
	}
}

func TestExternalACPStopsAnAgentThatNeverOpensASession(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	previous := acpSetupBudget.set(time.Second)
	defer acpSetupBudget.set(previous)
	run, err := newExternalACPRuntime(Profile{
		Program: exe, PluginID: "alpha", PluginArgs: []string{"acp"}, AgentID: "test", ContextKey: t.Name(),
		Env: map[string]string{stdACPFakeEnv: "silent-session"},
	}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for range run.Events {
	}
	outcome := <-run.Outcome
	if outcome.Status != statusFailed || !outcome.ExitConfirmed || !strings.Contains(outcome.Error, "deadline exceeded") {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestACPSessionSurvivesAnUnknownOptionShape(t *testing.T) {
	session := decodeACPSession(json.RawMessage(`{"sessionId":"one","configOptions":[
		{"id":"web_search","type":"boolean","currentValue":true},
		{"id":"model","category":"model","currentValue":"fast","options":[{"value":"fast","name":"Fast"}]}]}`))
	if session.SessionID != "one" || session.currentModel() != "fast" {
		t.Fatalf("session = %+v", session)
	}
	if session := decodeACPSession(json.RawMessage(`{"sessionId":"one"`)); session.SessionID != "" {
		t.Fatal("accepted a truncated reply")
	}
}

func TestACPConfigUpdateKeepsSelectOptions(t *testing.T) {
	frame := acpFrame{Method: "session/update", Params: json.RawMessage(`{"sessionId":"one","update":{"sessionUpdate":"config_option_update","configOptions":[
        {"id":"web_search","type":"boolean","currentValue":true},
        {"id":"model","category":"model","currentValue":"fast","options":[{"value":"fast","name":"Fast"}]}]}}`)}
	observer := newACPUsageObserver(nil)
	observer.handle(frame)
	if session, ok := observer.updatedSession(acpSession{SessionID: "one"}); !ok || session.currentModel() != "fast" {
		t.Error("catalog dropped the model update")
	}
	turn := acpTurn{proc: &acpProcess{}}
	turn.handle(frame)
	if session := turn.proc.openedSession(acpSession{SessionID: "one"}); session.currentModel() != "fast" {
		t.Error("turn dropped the early model update")
	}
}

func TestACPEarlyOptionsStayWithTheirSession(t *testing.T) {
	p := &acpProcess{sessionConfig: acpSession{SessionID: "one", ConfigOptions: []acpConfigOption{{}}}}
	if len(p.openedSession(acpSession{SessionID: "one"}).ConfigOptions) != 1 {
		t.Fatal("dropped early notification")
	}
	if len(p.openedSession(acpSession{SessionID: "two"}).ConfigOptions) != 0 {
		t.Fatal("leaked options across sessions")
	}
}

func TestACPCommandReviewMatchesActivity(t *testing.T) {
	d := &acpDialect{}
	for _, kind := range []string{"", "other", "execute"} {
		call := acpUpdate{Kind: kind, Name: "bash", RawInput: json.RawMessage(`{"command":"echo hello"}`)}
		request, _ := d.review("acp", call, t.TempDir())
		action := request.Action
		if action.Surface != "shell" || action.Command != "echo hello" || d.activity(call.Name, kind, d.input(call.RawInput)) != ActivityCommand {
			t.Errorf("inconsistent command for kind %q: %+v", kind, action)
		}
	}
	for _, kind := range []string{"", "other", "execute"} {
		call := acpUpdate{Kind: kind, Name: "mcp__example__status", RawInput: json.RawMessage(`{"command":"echo hello"}`)}
		request, _ := d.review("acp", call, t.TempDir())
		action := request.Action
		if action.Surface != "other" || action.Tool != call.Name || action.Command != "" || d.activity(call.Name, kind, d.input(call.RawInput)) != ActivityTool {
			t.Errorf("lost MCP identity for kind %q: %+v", kind, action)
		}
	}
	if acpCommand("unknown", "other", map[string]any{"command": "example"}) || acpCommand("bash", "read", map[string]any{"command": "example"}) || acpCommand("bash", "", nil) {
		t.Fatal("non-command classified as shell")
	}
}

func TestExternalACPEndTurnDoesNotAssumeBackgroundOrUsageSemantics(t *testing.T) {
	turn := acpTurn{dialect: &acpDialect{}, tools: map[string]BackgroundTool{"unfinished": {}}, events: make(chan Event, 1), runCtx: t.Context()}
	if err := turn.waitForTools(); err != nil || len(turn.events) != 0 {
		t.Fatalf("waited for stale progress: %v", err)
	}
	reason, known, _ := turn.recordPromptUsage("model", json.RawMessage(`{"stopReason":"end_turn","usage":{"inputTokens":300,"cachedReadTokens":150}}`), nil, nil)
	if reason != "end_turn" || known {
		t.Fatal("inferred per-prompt usage")
	}
}

func TestACPDeadlineInterruptsBlockedWrite(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	defer func() { _ = w.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	procCtx, abort := context.WithCancel(t.Context())
	defer abort()
	proc := &acpProcess{stdin: w, cancel: abort}
	c := newACPConn(w, nil, proc.abortWrite)
	proc.conn = c
	done := make(chan error, 1)
	go func() { _, err := c.call(ctx, "session/prompt", strings.Repeat("x", 4<<20)); done <- err }()
	select {
	case err := <-done:
		if proc.alive() || procCtx.Err() == nil || !errors.Is(err, context.DeadlineExceeded) || len(c.pending) != 0 {
			t.Fatalf("pending request: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("blocked after cancellation")
	}
}

func TestExternalACPStopHookContinuationUsesSameSession(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	record := filepath.Join(dir, "calls")
	rt := newExternalACPRuntime(Profile{Program: exe, PluginID: "sample", PluginArgs: []string{"acp"}, ContextKey: dir, AgentID: "agent", Env: map[string]string{stdACPFakeEnv: "send-cli", stdACPFakeRecordEnv: record}})
	t.Cleanup(func() {
		if err := StopParkedExternalACPResidents("sample", "test_cleanup"); err != nil {
			t.Error(err)
		}
	})
	var checks []bool
	run, err := rt.Start(t.Context(), "start", RunSpec{Dir: dir, SystemPrompt: "original policy", StopHook: func(_ context.Context, req StopHookRequest) StopHookDecision {
		checks = append(checks, req.StopHookActive)
		if len(checks) == 1 {
			return StopHookDecision{Action: "block", Reason: "Continue the task."}
		}
		return StopHookDecision{Action: "allow"}
	}})
	if err != nil {
		t.Fatal(err)
	}
	_, out := drainAgy(t, run)
	calls := readACPRequests(t, record)
	prompts := calls["session/prompt"]
	if out.Status != statusCompleted || out.Usage != nil || !slices.Equal(checks, []bool{false, true}) || len(prompts) != 2 || len(calls["session/new"]) != 1 {
		t.Fatalf("unexpected continuation: status=%s, checks=%v, prompts=%v", out.Status, checks, prompts)
	}
	for _, prompt := range prompts {
		params, _ := prompt["params"].(map[string]any)
		if params["sessionId"] != "std-sess-1" {
			t.Fatalf("wrong continuation session: %v", params)
		}
	}
}
