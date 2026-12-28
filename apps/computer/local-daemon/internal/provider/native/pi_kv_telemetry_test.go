package native

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type piKVCacheLogRecord struct {
	Msg                         string   `json:"msg"`
	OperationID                 string   `json:"operation_id"`
	TurnIndex                   int      `json:"turn_index"`
	Provider                    string   `json:"provider"`
	Model                       string   `json:"model"`
	Engine                      string   `json:"engine"`
	InputTokens                 int64    `json:"input_tokens"`
	CacheReadTokens             int64    `json:"cache_read_tokens"`
	CacheWriteTokens            int64    `json:"cache_write_tokens"`
	PromptTokens                int64    `json:"prompt_tokens"`
	OutputTokens                int64    `json:"output_tokens"`
	KVHitRatio                  float64  `json:"kv_hit_ratio"`
	DeferredToolsLoaded         bool     `json:"deferred_tools_loaded"`
	ReasoningEffort             string   `json:"reasoning_effort"`
	EffortChanged               bool     `json:"effort_changed"`
	MidConvoSystemPatchSections []string `json:"mid_convo_system_patch_sections"`
}

func piKVCacheLogRecordEqual(a, b piKVCacheLogRecord) bool {
	return a.Msg == b.Msg &&
		a.OperationID == b.OperationID &&
		a.TurnIndex == b.TurnIndex &&
		a.Provider == b.Provider &&
		a.Model == b.Model &&
		a.Engine == b.Engine &&
		a.InputTokens == b.InputTokens &&
		a.CacheReadTokens == b.CacheReadTokens &&
		a.CacheWriteTokens == b.CacheWriteTokens &&
		a.PromptTokens == b.PromptTokens &&
		a.OutputTokens == b.OutputTokens &&
		a.KVHitRatio == b.KVHitRatio &&
		a.DeferredToolsLoaded == b.DeferredToolsLoaded &&
		a.ReasoningEffort == b.ReasoningEffort &&
		a.EffortChanged == b.EffortChanged &&
		slices.Equal(a.MidConvoSystemPatchSections, b.MidConvoSystemPatchSections)
}

func parsePiKVCacheRawLogs(t *testing.T, raw string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(line), &doc); err != nil {
			t.Fatalf("unmarshal raw log line %q: %v", line, err)
		}
		if doc["msg"] == piTurnKVCacheEvent {
			out = append(out, doc)
		}
	}
	return out
}

func parsePiKVCacheLogs(t *testing.T, raw string) []piKVCacheLogRecord {
	t.Helper()
	var out []piKVCacheLogRecord
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var record piKVCacheLogRecord
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("unmarshal log line %q: %v", line, err)
		}
		if record.Msg == piTurnKVCacheEvent {
			out = append(out, record)
		}
	}
	return out
}

func piDecodeEventFrame(t *testing.T, payload map[string]any) piEventFrame {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var frame piEventFrame
	if err := json.Unmarshal(raw, &frame); err != nil {
		t.Fatal(err)
	}
	return frame
}

func TestPiClassifyEngine(t *testing.T) {
	cases := []struct {
		name        string
		provider    string
		localEngine string
		want        string
	}{
		{
			name:        "local_engine_polystrata_without_poly_slug",
			provider:    "localmodels-lib-gemma-4-26b-q4-k-m",
			localEngine: "polystrata",
			want:        "polystrata",
		},
		{
			name:        "managed_alias_without_kit_family",
			provider:    "localmodels-lib-swift-1-5-iq3-s",
			localEngine: "strata",
			want:        "unknown",
		},
		{
			name:        "managed_unknown_on_loopback",
			provider:    "localmodels-lib-local",
			localEngine: "unknown",
			want:        "unknown",
		},
		{
			name:        "managed_splash_on_loopback",
			provider:    "localmodels-lib-local",
			localEngine: "splash",
			want:        "splash",
		},
		{
			name:        "local_engine_mlx",
			provider:    "localmodels-lib-qwen3-8b-mlx-4bit",
			localEngine: "mlx",
			want:        "mlx",
		},
		{
			name:     "mlx_provider",
			provider: "mlx",
			want:     "mlx",
		},
		{
			name:     "polystrata_provider",
			provider: "polystrata",
			want:     "polystrata",
		},
		{
			name:     "unmanaged_provider_is_not_an_engine",
			provider: "strata",
			want:     "strata",
		},
		{
			name:        "llama_cpp_poly_coder_slug_is_not_polystrata",
			provider:    "localmodels-lib-poly-coder-q4-k-m",
			localEngine: "llama.cpp",
			want:        "llama.cpp",
		},
		{
			name:     "managed_missing_kit_family",
			provider: "localmodels-lib-inkling-2-mini-ud-q4-k-m",
			want:     "unknown",
		},
		{
			name:     "custom_provider_is_not_an_engine",
			provider: "custom-local",
			want:     "custom-local",
		},
		{
			name:     "byok_loopback_path_proxy_stays_byok",
			provider: "localmodels-byok",
			want:     "localmodels-byok",
		},
		{
			name:     "cloud_provider",
			provider: "anthropic",
			want:     "anthropic",
		},
		{
			name: "empty_fallback",
			want: "cloud",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := piClassifyEngine(tc.provider, tc.localEngine)
			if got != tc.want {
				t.Fatalf("piClassifyEngine(%q, %q) = %q, want %q", tc.provider, tc.localEngine, got, tc.want)
			}
		})
	}
}

func TestPiWireUsageBoundsAndSaturatingPromptTokens(t *testing.T) {
	got := (piWireUsage{
		Input:      math.NaN(),
		Output:     math.Inf(1),
		CacheRead:  math.Inf(-1),
		CacheWrite: -42,
		Reasoning:  math.NaN(),
	}).count()
	if got != (TokenCount{}) {
		t.Fatalf("non-finite usage count = %+v, want zero TokenCount", got)
	}

	huge := (piWireUsage{
		Input:      1e30,
		Output:     100,
		CacheRead:  1e30,
		CacheWrite: 1e30,
		Reasoning:  1e30,
	}).count()
	if huge.Input != math.MaxInt64 || huge.CacheRead != math.MaxInt64 || huge.CacheWrite != math.MaxInt64 || huge.Reasoning != 100 {
		t.Fatalf("huge usage count = %+v", huge)
	}
	if sum := piSaturatingAddInt64(piSaturatingAddInt64(huge.Input, huge.CacheRead), huge.CacheWrite); sum != math.MaxInt64 {
		t.Fatalf("saturating sum = %d, want MaxInt64", sum)
	}
}

func TestPiTurnKVCacheTelemetryMultiTurnAndEngines(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)

	t.Run("extension_status_turn0_turn1_deferred_turn2_timings_and_zero_usage_rejection", func(t *testing.T) {
		var logs piSyncBuffer
		logger := slog.New(slog.NewJSONHandler(&logs, nil))
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)

		proc := &piProcess{sessionID: "sess-kv-ext", pending: map[string]chan piReply{}}
		turn := newPiTurn(ctx, cancel, proc, false, releaseFence{}, logger)
		turn.operationID = "op-kv-ext"
		turn.localEngine = "llama.cpp"
		if err := proc.bind(turn); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { proc.unbind(turn) })

		sendKVStatus := func(meta map[string]any) {
			statusText, err := json.Marshal(meta)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(map[string]any{
				"type":       "extension_ui_request",
				"id":         "kv-status",
				"method":     "setStatus",
				"statusKey":  piKVCacheStatusKey,
				"statusText": string(statusText),
			})
			if err != nil {
				t.Fatal(err)
			}
			proc.answerDialog(raw)
		}

		turn.apply(piDecodeEventFrame(t, map[string]any{"type": "agent_start"}), now)

		// Zeroed usage on pre-response error or aborted assistant messages must
		// not emit any pi.turn.kv_cache record.
		turn.apply(piDecodeEventFrame(t, map[string]any{"type": "turn_start", "turnIndex": 0}), now)
		turn.apply(piDecodeEventFrame(t, map[string]any{
			"type": "message_end",
			"message": map[string]any{
				"role":         "assistant",
				"provider":     "localmodels-lib-inkling-2-mini-ud-q4-k-m",
				"model":        "Inkling-2-Mini-UD-Q4_K_M",
				"stopReason":   "error",
				"errorMessage": "connection refused",
				"content":      []any{},
				"usage":        map[string]any{"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0},
			},
		}), now)
		turn.apply(piDecodeEventFrame(t, map[string]any{
			"type": "message_end",
			"message": map[string]any{
				"role":       "assistant",
				"provider":   "localmodels-lib-inkling-2-mini-ud-q4-k-m",
				"model":      "Inkling-2-Mini-UD-Q4_K_M",
				"stopReason": "aborted",
				"content":    []any{},
				"usage":      map[string]any{"input": 0, "output": 10, "cacheRead": 0, "cacheWrite": 0},
			},
		}), now)
		if got := parsePiKVCacheLogs(t, logs.String()); len(got) != 0 {
			t.Fatalf("zero-prompt error/aborted messages logged %+v, want none", got)
		}

		// Turn 0: Poly-Coder on llama.cpp (bare "poly" in model & provider slug)
		// must classify as llama.cpp, never polystrata.
		turn.apply(piDecodeEventFrame(t, map[string]any{"type": "turn_start", "turnIndex": 0}), now)
		sendKVStatus(map[string]any{
			"turnIndex":           0,
			"provider":            "localmodels-lib-poly-coder-q4-k-m",
			"model":               "Poly-Coder-Q4_K_M",
			"deferredToolsLoaded": false,
		})
		turn.apply(piDecodeEventFrame(t, map[string]any{
			"type": "message_end",
			"message": map[string]any{
				"role":       "assistant",
				"provider":   "localmodels-lib-poly-coder-q4-k-m",
				"model":      "Poly-Coder-Q4_K_M",
				"stopReason": "toolUse",
				"content":    []any{},
				"usage":      map[string]any{"input": 2000, "output": 30, "cacheRead": 0, "cacheWrite": 0},
			},
		}), now)

		// Turn 1: deferred MCP tools loaded after tool_search.
		turn.apply(piDecodeEventFrame(t, map[string]any{"type": "turn_start", "turnIndex": 1}), now)
		sendKVStatus(map[string]any{
			"turnIndex":           1,
			"provider":            "localmodels-lib-poly-coder-q4-k-m",
			"model":               "Poly-Coder-Q4_K_M",
			"deferredToolsLoaded": true,
		})
		turn.apply(piDecodeEventFrame(t, map[string]any{
			"type": "message_end",
			"message": map[string]any{
				"role":       "assistant",
				"provider":   "localmodels-lib-poly-coder-q4-k-m",
				"model":      "Poly-Coder-Q4_K_M",
				"stopReason": "toolUse",
				"content":    []any{},
				"usage":      map[string]any{"input": 500, "output": 45, "cacheRead": 1500, "cacheWrite": 0},
			},
		}), now)

		// Turn 2: llama.cpp SSE timings.cache_n=7200, timings.prompt_n=800 when
		// message.usage has input=8000, cacheRead=0 because cached_tokens was absent.
		turn.apply(piDecodeEventFrame(t, map[string]any{"type": "turn_start", "turnIndex": 2}), now)
		sendKVStatus(map[string]any{
			"turnIndex":           2,
			"provider":            "localmodels-lib-poly-coder-q4-k-m",
			"model":               "Poly-Coder-Q4_K_M",
			"inputTokens":         800,
			"cacheReadTokens":     7200,
			"cacheWriteTokens":    0,
			"outputTokens":        120,
			"deferredToolsLoaded": true,
		})
		turn.apply(piDecodeEventFrame(t, map[string]any{
			"type": "message_end",
			"message": map[string]any{
				"role":       "assistant",
				"provider":   "localmodels-lib-poly-coder-q4-k-m",
				"model":      "Poly-Coder-Q4_K_M",
				"stopReason": "stop",
				"content":    []any{map[string]any{"type": "text", "text": "done"}},
				"usage":      map[string]any{"input": 8000, "output": 120, "cacheRead": 0, "cacheWrite": 0},
			},
		}), now)

		records := parsePiKVCacheLogs(t, logs.String())
		if len(records) != 3 {
			t.Fatalf("records = %+v, want 3", records)
		}
		want := []piKVCacheLogRecord{
			{
				Msg: piTurnKVCacheEvent, OperationID: "op-kv-ext", TurnIndex: 0,
				Provider: "localmodels-lib-poly-coder-q4-k-m", Model: "Poly-Coder-Q4_K_M", Engine: "llama.cpp",
				InputTokens: 2000, CacheReadTokens: 0, CacheWriteTokens: 0, PromptTokens: 2000, OutputTokens: 30,
				KVHitRatio: 0, DeferredToolsLoaded: false,
			},
			{
				Msg: piTurnKVCacheEvent, OperationID: "op-kv-ext", TurnIndex: 1,
				Provider: "localmodels-lib-poly-coder-q4-k-m", Model: "Poly-Coder-Q4_K_M", Engine: "llama.cpp",
				InputTokens: 500, CacheReadTokens: 1500, CacheWriteTokens: 0, PromptTokens: 2000, OutputTokens: 45,
				KVHitRatio: 0.75, DeferredToolsLoaded: true,
			},
			{
				Msg: piTurnKVCacheEvent, OperationID: "op-kv-ext", TurnIndex: 2,
				Provider: "localmodels-lib-poly-coder-q4-k-m", Model: "Poly-Coder-Q4_K_M", Engine: "llama.cpp",
				InputTokens: 800, CacheReadTokens: 7200, CacheWriteTokens: 0, PromptTokens: 8000, OutputTokens: 120,
				KVHitRatio: 0.9, DeferredToolsLoaded: true,
			},
		}
		for i := range want {
			if !piKVCacheLogRecordEqual(records[i], want[i]) {
				t.Fatalf("record[%d] = %+v, want %+v", i, records[i], want[i])
			}
		}
	})

	t.Run("rpc_frames_zero_match_tool_search_and_intra_run_agent_start_reset", func(t *testing.T) {
		var logs piSyncBuffer
		logger := slog.New(slog.NewJSONHandler(&logs, nil))
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)

		proc := &piProcess{
			sessionID: "sess-kv-rpc",
		}
		turn := newPiTurn(ctx, cancel, proc, false, releaseFence{}, logger)
		turn.operationID = "op-kv-rpc"

		turn.apply(piDecodeEventFrame(t, map[string]any{"type": "agent_start"}), now)
		// Turn 0 calls tool_search with 0 matches (details.loaded = []): must stay false.
		turn.apply(piDecodeEventFrame(t, map[string]any{
			"type": "message_end",
			"message": map[string]any{
				"role":       "assistant",
				"provider":   "loopback-llama",
				"model":      "Inkling-2-Mini-UD-Q4_K_M",
				"stopReason": "toolUse",
				"content":    []any{},
				"usage":      map[string]any{"input": 0, "output": 20, "cacheRead": 0, "cacheWrite": 1600},
			},
		}), now)
		turn.apply(piDecodeEventFrame(t, map[string]any{
			"type":       "tool_execution_end",
			"toolName":   "tool_search",
			"toolCallId": "call-ts-empty",
			"isError":    false,
			"result": map[string]any{
				"content": []any{map[string]any{"type": "text", "text": "No matching tools found."}},
				"details": map[string]any{"loaded": []string{}},
			},
		}), now)

		// Turn 1 still has DeferredToolsLoaded == false, then loads 1 deferred tool.
		turn.apply(piDecodeEventFrame(t, map[string]any{
			"type": "message_end",
			"message": map[string]any{
				"role":       "assistant",
				"provider":   "loopback-llama",
				"model":      "Inkling-2-Mini-UD-Q4_K_M",
				"stopReason": "toolUse",
				"content":    []any{},
				"usage":      map[string]any{"input": 100, "output": 20, "cacheRead": 1500, "cacheWrite": 0},
			},
		}), now)
		turn.apply(piDecodeEventFrame(t, map[string]any{
			"type":       "tool_execution_end",
			"toolName":   "tool_search",
			"toolCallId": "call-ts-loaded",
			"isError":    false,
			"result": map[string]any{
				"content": []any{map[string]any{"type": "text", "text": "Loaded 1 tool."}},
				"details": map[string]any{"loaded": []string{"mcp__computer__ui_exec"}},
			},
		}), now)

		// Intra-run retry emits a second agent_start while t.running is already true:
		// turnIndex resets to 0 while deferred_tools_loaded stays true.
		turn.apply(piDecodeEventFrame(t, map[string]any{"type": "agent_start"}), now)
		turn.apply(piDecodeEventFrame(t, map[string]any{
			"type": "message_end",
			"message": map[string]any{
				"role":       "assistant",
				"provider":   "loopback-llama",
				"model":      "Inkling-2-Mini-UD-Q4_K_M",
				"stopReason": "stop",
				"content":    []any{},
				"usage":      map[string]any{"input": 400, "output": 35, "cacheRead": 1600, "cacheWrite": 0},
			},
		}), now)

		records := parsePiKVCacheLogs(t, logs.String())
		if len(records) != 3 {
			t.Fatalf("records = %+v, want 3", records)
		}
		if records[0].TurnIndex != 0 || records[0].Engine != "loopback-llama" || records[0].PromptTokens != 1600 || records[0].DeferredToolsLoaded {
			t.Fatalf("turn 0 record = %+v", records[0])
		}
		if records[1].TurnIndex != 1 || records[1].DeferredToolsLoaded {
			t.Fatalf("turn 1 after 0-match tool_search = %+v, want DeferredToolsLoaded=false", records[1])
		}
		if records[2].TurnIndex != 0 || !records[2].DeferredToolsLoaded || records[2].KVHitRatio != 0.8 {
			t.Fatalf("retry turn 0 record = %+v, want TurnIndex=0 DeferredToolsLoaded=true KVHitRatio=0.8", records[2])
		}
	})

	t.Run("structured_local_engine_supports_polystrata_mlx_llama_and_updates_on_resident_reuse", func(t *testing.T) {
		h := piNewResidentHome(t, nil)
		var logs piSyncBuffer
		h.profile.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
		h.profile.TaskID = "op-poly-1"
		h.profile.LocalEngine = "polystrata"

		const gemmaModel = "localmodels-lib-gemma-4-26b-q4-k-m/Gemma-4-26B-Q4_K_M"
		if _, out := h.turn("first", RunSpec{AssignSessionID: "sess-gemma", Model: gemmaModel}); out.Status != statusCompleted {
			t.Fatalf("first turn = %+v", out)
		}

		h.profile.TaskID = "op-mlx-2"
		h.profile.LocalEngine = "mlx"
		if _, out := h.turn("second", RunSpec{ResumeID: "sess-gemma", Model: gemmaModel}); out.Status != statusCompleted || h.lines("spawn") != 1 {
			t.Fatalf("mlx reused turn = %+v spawns=%d", out, h.lines("spawn"))
		}

		// Reusing the same parked process with updated Profile.LocalEngine must
		// adopt the new Operation's LocalEngine rather than freezing on piProcess.
		h.profile.TaskID = "op-llama-3"
		h.profile.LocalEngine = "llama.cpp"
		if _, out := h.turn("third", RunSpec{ResumeID: "sess-gemma", Model: gemmaModel}); out.Status != statusCompleted || h.lines("spawn") != 1 {
			t.Fatalf("llama reused turn = %+v spawns=%d", out, h.lines("spawn"))
		}

		records := parsePiKVCacheLogs(t, logs.String())
		if len(records) != 3 {
			t.Fatalf("records = %+v, want 3", records)
		}
		if records[0].OperationID != "op-poly-1" || records[0].Engine != "polystrata" {
			t.Fatalf("run 1 record = %+v, want op-poly-1 / polystrata", records[0])
		}
		if records[1].OperationID != "op-mlx-2" || records[1].Engine != "mlx" {
			t.Fatalf("run 2 record = %+v, want op-mlx-2 / mlx", records[1])
		}
		if records[2].OperationID != "op-llama-3" || records[2].Engine != "llama.cpp" {
			t.Fatalf("run 3 record = %+v, want op-llama-3 / llama.cpp", records[2])
		}
	})

	t.Run("warmup_pi_prefix_logs_polystrata_kv_cache", func(t *testing.T) {
		program, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		temp := t.TempDir()
		extPath := filepath.Join(temp, "pi-mcp.mjs")
		if err := os.WriteFile(extPath, []byte("// fake extension\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		instructionsPath := filepath.Join(temp, "meta.md")
		if err := os.WriteFile(instructionsPath, []byte("Static prefix"), 0o600); err != nil {
			t.Fatal(err)
		}
		var logs piSyncBuffer
		profile := Profile{
			Program:             program,
			ManagedMCPExtension: extPath,
			TaskID:              "op-warmup-kv",
			LocalEngine:         "polystrata",
			Logger:              slog.New(slog.NewJSONHandler(&logs, nil)),
			Env: map[string]string{
				piFakeEnv: "prefix-warmup",
			},
		}
		pin := fixtureWarmup("linger-meta", "ram")
		if err := WarmupPiPrefix(t.Context(), profile, temp, instructionsPath, "localmodels/test-qwen", "", pin, nil); err != nil {
			t.Fatalf("WarmupPiPrefix: %v", err)
		}
		records := parsePiKVCacheLogs(t, logs.String())
		if len(records) != 1 {
			t.Fatalf("records = %+v, want 1", records)
		}
		got := records[0]
		if got.OperationID != "op-warmup-kv" || got.TurnIndex != 0 || got.Provider != "localmodels" || got.Model != "test-qwen" || got.Engine != "polystrata" || got.InputTokens != 100 || got.CacheWriteTokens != 100 || got.PromptTokens != 200 || got.KVHitRatio != 0 || got.DeferredToolsLoaded {
			t.Fatalf("warmup record = %+v", got)
		}
	})

	t.Run("reasoning_effort_effort_changed_and_mid_convo_system_patch_sections", func(t *testing.T) {
		sendKVStatus := func(proc *piProcess, meta map[string]any) {
			statusText, err := json.Marshal(meta)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(map[string]any{
				"type":       "extension_ui_request",
				"id":         "kv-status",
				"method":     "setStatus",
				"statusKey":  piKVCacheStatusKey,
				"statusText": string(statusText),
			})
			if err != nil {
				t.Fatal(err)
			}
			proc.answerDialog(raw)
		}

		// Legacy payload omitting new fields (and any legacy JS-side effortChanged)
		// logs empty effort, effort_changed=false, omits patch sections, and does not
		// trigger a false effort_changed=true when a subsequent turn emits an effort
		// (rolling-upgrade compatibility).
		{
			var logs piSyncBuffer
			logger := slog.New(slog.NewJSONHandler(&logs, nil))
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)

			proc := &piProcess{sessionID: "sess-kv-legacy", pending: map[string]chan piReply{}}
			turn := newPiTurn(ctx, cancel, proc, false, releaseFence{}, logger)
			turn.operationID = "op-kv-legacy"
			turn.localEngine = "polystrata"
			if err := proc.bind(turn); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { proc.unbind(turn) })

			turn.apply(piDecodeEventFrame(t, map[string]any{"type": "agent_start"}), now)
			turn.apply(piDecodeEventFrame(t, map[string]any{"type": "turn_start", "turnIndex": 0}), now)
			sendKVStatus(proc, map[string]any{
				"turnIndex":     0,
				"provider":      "polystrata",
				"model":         "demo",
				"effortChanged": true,
			})
			turn.apply(piDecodeEventFrame(t, map[string]any{
				"type": "message_end",
				"message": map[string]any{
					"role":       "assistant",
					"provider":   "polystrata",
					"model":      "demo",
					"stopReason": "toolUse",
					"content":    []any{},
					"usage":      map[string]any{"input": 1000, "output": 20, "cacheRead": 0, "cacheWrite": 0},
				},
			}), now)
			turn.apply(piDecodeEventFrame(t, map[string]any{"type": "turn_start", "turnIndex": 1}), now)
			sendKVStatus(proc, map[string]any{
				"turnIndex":       1,
				"provider":        "polystrata",
				"model":           "demo",
				"reasoningEffort": "high",
			})
			turn.apply(piDecodeEventFrame(t, map[string]any{
				"type": "message_end",
				"message": map[string]any{
					"role":       "assistant",
					"provider":   "polystrata",
					"model":      "demo",
					"stopReason": "stop",
					"content":    []any{},
					"usage":      map[string]any{"input": 200, "output": 20, "cacheRead": 800, "cacheWrite": 0},
				},
			}), now)

			records := parsePiKVCacheLogs(t, logs.String())
			rawRecords := parsePiKVCacheRawLogs(t, logs.String())
			if len(records) != 2 || len(rawRecords) != 2 {
				t.Fatalf("legacy records=%d rawRecords=%d, want 2", len(records), len(rawRecords))
			}
			if records[0].ReasoningEffort != "" || records[0].EffortChanged || len(records[0].MidConvoSystemPatchSections) != 0 {
				t.Fatalf("legacy turn 0 record = %+v", records[0])
			}
			if _, has := rawRecords[0]["mid_convo_system_patch_sections"]; has {
				t.Fatalf("legacy turn 0 clean log must omit mid_convo_system_patch_sections, got %v", rawRecords[0])
			}
			if gotEffort, has := rawRecords[0]["reasoning_effort"]; !has || gotEffort != "" {
				t.Fatalf("legacy turn 0 reasoning_effort = (%v, has=%v), want empty string", gotEffort, has)
			}
			if gotChanged, has := rawRecords[0]["effort_changed"]; !has || gotChanged != false {
				t.Fatalf("legacy turn 0 effort_changed = (%v, has=%v), want false", gotChanged, has)
			}
			if records[1].ReasoningEffort != "high" || records[1].EffortChanged {
				t.Fatalf("rolling-upgrade turn 1 record = %+v, want high / false", records[1])
			}
		}

		// Standalone piTurn (empty sessionDir) computes effort_changed per turn
		// and normalizes effort and mid-conversation system patch sections.
		var logs piSyncBuffer
		logger := slog.New(slog.NewJSONHandler(&logs, nil))
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)

		proc := &piProcess{sessionID: "sess-kv-effort", pending: map[string]chan piReply{}}
		turn := newPiTurn(ctx, cancel, proc, false, releaseFence{}, logger)
		turn.operationID = "op-kv-effort"
		turn.localEngine = "polystrata"
		if err := proc.bind(turn); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { proc.unbind(turn) })

		turn.apply(piDecodeEventFrame(t, map[string]any{"type": "agent_start"}), now)

		// Turn 0: " OFF " normalizes to "none", first observation => effort_changed=false,
		// whitespace-only patch sections are omitted.
		turn.apply(piDecodeEventFrame(t, map[string]any{"type": "turn_start", "turnIndex": 0}), now)
		sendKVStatus(proc, map[string]any{
			"turnIndex":                   0,
			"provider":                    "polystrata",
			"model":                       "demo",
			"reasoningEffort":             " OFF ",
			"midConvoSystemPatchSections": []string{"", "   "},
		})
		turn.apply(piDecodeEventFrame(t, map[string]any{
			"type": "message_end",
			"message": map[string]any{
				"role":       "assistant",
				"provider":   "polystrata",
				"model":      "demo",
				"stopReason": "toolUse",
				"content":    []any{},
				"usage":      map[string]any{"input": 100, "output": 20, "cacheRead": 900, "cacheWrite": 0},
			},
		}), now)

		// Turn 1: effort changes to "Medium" => effort_changed=true, mid-convo patch
		// sections trimmed and deduplicated.
		turn.apply(piDecodeEventFrame(t, map[string]any{"type": "turn_start", "turnIndex": 1}), now)
		sendKVStatus(proc, map[string]any{
			"turnIndex":                   1,
			"provider":                    "polystrata",
			"model":                       "demo",
			"reasoningEffort":             " Medium ",
			"midConvoSystemPatchSections": []string{" mcp_servers ", "preamble", "mcp_servers", ""},
		})
		turn.apply(piDecodeEventFrame(t, map[string]any{
			"type": "message_end",
			"message": map[string]any{
				"role":       "assistant",
				"provider":   "polystrata",
				"model":      "demo",
				"stopReason": "toolUse",
				"content":    []any{},
				"usage":      map[string]any{"input": 800, "output": 30, "cacheRead": 200, "cacheWrite": 0},
			},
		}), now)

		// Turn 2: effort stays "medium" => effort_changed=false.
		turn.apply(piDecodeEventFrame(t, map[string]any{"type": "turn_start", "turnIndex": 2}), now)
		sendKVStatus(proc, map[string]any{
			"turnIndex":       2,
			"provider":        "polystrata",
			"model":           "demo",
			"reasoningEffort": "medium",
		})
		turn.apply(piDecodeEventFrame(t, map[string]any{
			"type": "message_end",
			"message": map[string]any{
				"role":       "assistant",
				"provider":   "polystrata",
				"model":      "demo",
				"stopReason": "toolUse",
				"content":    []any{},
				"usage":      map[string]any{"input": 100, "output": 20, "cacheRead": 900, "cacheWrite": 0},
			},
		}), now)

		// Turn 3: empty reasoningEffort ("") after "medium" does not emit
		// effort_changed=true and does not clobber the tracked "medium" effort.
		turn.apply(piDecodeEventFrame(t, map[string]any{"type": "turn_start", "turnIndex": 3}), now)
		sendKVStatus(proc, map[string]any{
			"turnIndex": 3,
			"provider":  "polystrata",
			"model":     "demo",
		})
		turn.apply(piDecodeEventFrame(t, map[string]any{
			"type": "message_end",
			"message": map[string]any{
				"role":       "assistant",
				"provider":   "polystrata",
				"model":      "demo",
				"stopReason": "toolUse",
				"content":    []any{},
				"usage":      map[string]any{"input": 100, "output": 20, "cacheRead": 900, "cacheWrite": 0},
			},
		}), now)

		// Turn 4: "medium" after "" still matches tracked "medium" => effort_changed=false.
		turn.apply(piDecodeEventFrame(t, map[string]any{"type": "turn_start", "turnIndex": 4}), now)
		sendKVStatus(proc, map[string]any{
			"turnIndex":       4,
			"provider":        "polystrata",
			"model":           "demo",
			"reasoningEffort": "medium",
		})
		turn.apply(piDecodeEventFrame(t, map[string]any{
			"type": "message_end",
			"message": map[string]any{
				"role":       "assistant",
				"provider":   "polystrata",
				"model":      "demo",
				"stopReason": "toolUse",
				"content":    []any{},
				"usage":      map[string]any{"input": 100, "output": 20, "cacheRead": 900, "cacheWrite": 0},
			},
		}), now)

		// Turn 5: "off" ("none") after "medium" => effort_changed=true.
		turn.apply(piDecodeEventFrame(t, map[string]any{"type": "turn_start", "turnIndex": 5}), now)
		sendKVStatus(proc, map[string]any{
			"turnIndex":       5,
			"provider":        "polystrata",
			"model":           "demo",
			"reasoningEffort": "off",
		})
		turn.apply(piDecodeEventFrame(t, map[string]any{
			"type": "message_end",
			"message": map[string]any{
				"role":       "assistant",
				"provider":   "polystrata",
				"model":      "demo",
				"stopReason": "toolUse",
				"content":    []any{},
				"usage":      map[string]any{"input": 100, "output": 20, "cacheRead": 900, "cacheWrite": 0},
			},
		}), now)

		// Turn 6: "high" after "none" => effort_changed=true.
		turn.apply(piDecodeEventFrame(t, map[string]any{"type": "turn_start", "turnIndex": 6}), now)
		sendKVStatus(proc, map[string]any{
			"turnIndex":       6,
			"provider":        "polystrata",
			"model":           "demo",
			"reasoningEffort": "high",
		})
		turn.apply(piDecodeEventFrame(t, map[string]any{
			"type": "message_end",
			"message": map[string]any{
				"role":       "assistant",
				"provider":   "polystrata",
				"model":      "demo",
				"stopReason": "toolUse",
				"content":    []any{},
				"usage":      map[string]any{"input": 100, "output": 20, "cacheRead": 900, "cacheWrite": 0},
			},
		}), now)

		// Standalone piTurn in-run compaction clears per-turn tracked effort so
		// switching to "low" on Turn 7 logs effort_changed=false.
		turn.apply(piDecodeEventFrame(t, map[string]any{"type": "compaction_start", "reason": "threshold"}), now)
		turn.apply(piDecodeEventFrame(t, map[string]any{
			"type":      "compaction_end",
			"reason":    "threshold",
			"result":    map[string]any{"summary": "compacted"},
			"aborted":   false,
			"willRetry": false,
		}), now)
		turn.apply(piDecodeEventFrame(t, map[string]any{"type": "turn_start", "turnIndex": 7}), now)
		sendKVStatus(proc, map[string]any{
			"turnIndex":       7,
			"provider":        "polystrata",
			"model":           "demo",
			"reasoningEffort": "low",
		})
		turn.apply(piDecodeEventFrame(t, map[string]any{
			"type": "message_end",
			"message": map[string]any{
				"role":       "assistant",
				"provider":   "polystrata",
				"model":      "demo",
				"stopReason": "stop",
				"content":    []any{map[string]any{"type": "text", "text": "done"}},
				"usage":      map[string]any{"input": 100, "output": 20, "cacheRead": 900, "cacheWrite": 0},
			},
		}), now)

		records := parsePiKVCacheLogs(t, logs.String())
		rawRecords := parsePiKVCacheRawLogs(t, logs.String())
		if len(records) != 8 || len(rawRecords) != 8 {
			t.Fatalf("records=%d rawRecords=%d, want 8", len(records), len(rawRecords))
		}

		// Turn 0: " OFF " -> "none", effort_changed=false, blank patch sections omitted.
		if records[0].ReasoningEffort != "none" || records[0].EffortChanged || len(records[0].MidConvoSystemPatchSections) != 0 {
			t.Fatalf("turn 0 record = %+v", records[0])
		}
		if _, has := rawRecords[0]["mid_convo_system_patch_sections"]; has {
			t.Fatalf("turn 0 whitespace-only patch sections must be omitted, got %v", rawRecords[0])
		}

		// Turn 1: " Medium " -> "medium", effort_changed=true, sections=["mcp_servers", "preamble"].
		if records[1].ReasoningEffort != "medium" || !records[1].EffortChanged ||
			!slices.Equal(records[1].MidConvoSystemPatchSections, []string{"mcp_servers", "preamble"}) {
			t.Fatalf("turn 1 record = %+v", records[1])
		}
		if _, has := rawRecords[1]["mid_convo_system_patch_sections"]; !has {
			t.Fatalf("turn 1 log missing mid_convo_system_patch_sections: %v", rawRecords[1])
		}

		// Turn 2: "medium" unchanged -> effort_changed=false.
		if records[2].ReasoningEffort != "medium" || records[2].EffortChanged || len(records[2].MidConvoSystemPatchSections) != 0 {
			t.Fatalf("turn 2 record = %+v", records[2])
		}
		// Turn 3: "" after "medium" -> effort_changed=false (does not clobber).
		if records[3].ReasoningEffort != "" || records[3].EffortChanged {
			t.Fatalf("turn 3 record = %+v", records[3])
		}
		// Turn 4: "medium" after "" -> effort_changed=false (still matches "medium").
		if records[4].ReasoningEffort != "medium" || records[4].EffortChanged {
			t.Fatalf("turn 4 record = %+v", records[4])
		}
		// Turn 5: "off" ("none") after "medium" -> effort_changed=true.
		if records[5].ReasoningEffort != "none" || !records[5].EffortChanged {
			t.Fatalf("turn 5 record = %+v", records[5])
		}
		// Turn 6: "high" after "none" -> effort_changed=true.
		if records[6].ReasoningEffort != "high" || !records[6].EffortChanged {
			t.Fatalf("turn 6 record = %+v", records[6])
		}
		// Turn 7: "low" after successful compaction -> effort_changed=false.
		if records[7].ReasoningEffort != "low" || records[7].EffortChanged {
			t.Fatalf("turn 7 record = %+v", records[7])
		}
	})
}

func TestPiSessionKVEffortTrackingAcrossRecycleAndCompaction(t *testing.T) {
	t.Run("runtime_recycle_reuse_compaction_retry_and_missing_kv_meta", func(t *testing.T) {
		h := piNewResidentHome(t, map[string]string{
			piResidentEmitKVMetaEnv: "1",
			"PI_CODING_AGENT_DIR":   piNewCompactableAgentDir(t),
		})
		const sessionID = "sess-effort-recycle"
		const modelID = "localmodels-library/fixture-model"
		t.Cleanup(func() { piSessionKVEfforts.clear(h.sessionDir(sessionID)) })

		var logs piSyncBuffer
		h.profile.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
		h.profile.LocalEngine = "polystrata"

		// Run 1: session S with effort="low" => spawns=1, effort_changed=false.
		h.profile.TaskID = "op-run-1"
		if _, out := h.turn("first", RunSpec{AssignSessionID: sessionID, Model: modelID, Effort: "low"}); out.Status != statusCompleted {
			t.Fatalf("run 1 = %+v", out)
		}
		if spawns := h.lines("spawn"); spawns != 1 {
			t.Fatalf("run 1 spawns = %d, want 1", spawns)
		}

		// Run 2: SAME session S with effort="high" => resident recycles (spawns=2),
		// Daemon preserves tracked effort across recycle so effort_changed=true.
		h.profile.TaskID = "op-run-2"
		if _, out := h.turn("second", RunSpec{ResumeID: sessionID, Model: modelID, Effort: "high"}); out.Status != statusCompleted {
			t.Fatalf("run 2 = %+v", out)
		}
		if spawns := h.lines("spawn"); spawns != 2 {
			t.Fatalf("run 2 spawns = %d, want 2 (recycle on --thinking change)", spawns)
		}

		// Run 3: SAME session S with effort="high" => resident reused (spawns=2),
		// effort_changed=false.
		h.profile.TaskID = "op-run-3"
		if _, out := h.turn("third", RunSpec{ResumeID: sessionID, Model: modelID, Effort: "high"}); out.Status != statusCompleted {
			t.Fatalf("run 3 = %+v", out)
		}
		if spawns := h.lines("spawn"); spawns != 2 {
			t.Fatalf("run 3 spawns = %d, want 2 (resident reuse)", spawns)
		}

		// Missing kvMeta turn on session S must log empty effort, effort_changed=false,
		// and NOT clobber tracked effort ("high").
		h.profile.TaskID = "op-no-kv"
		if _, out := h.turn("no_kv_meta", RunSpec{ResumeID: sessionID, Model: modelID, Effort: "high"}); out.Status != statusCompleted {
			t.Fatalf("no_kv_meta run = %+v", out)
		}
		h.profile.TaskID = "op-after-no-kv"
		if _, out := h.turn("after-no-kv", RunSpec{ResumeID: sessionID, Model: modelID, Effort: "high"}); out.Status != statusCompleted {
			t.Fatalf("after-no-kv run = %+v", out)
		}

		// Parked compactPi succeeds => clears session S's tracked effort.
		parked := piTakeParkedForTest(t, h.profile.ContextKey)
		if res := parked.CompactWithPrepare(t.Context(), "", nil); res.Outcome != "compacted" {
			t.Fatalf("parked compact = %+v, want compacted", res)
		}

		// Run 4: post-compaction turn with effort="low" => fresh prefix, effort_changed=false.
		h.profile.TaskID = "op-run-4"
		if _, out := h.turn("fourth", RunSpec{ResumeID: sessionID, Model: modelID, Effort: "low"}); out.Status != statusCompleted {
			t.Fatalf("run 4 = %+v", out)
		}

		// Retryable zero-usage error on effort change ("low" -> "high") must not emit a
		// log or swallow effort_changed=true on the succeeding retry.
		h.profile.TaskID = "op-retry-zero"
		if _, out := h.turn("retry_zero_usage", RunSpec{ResumeID: sessionID, Model: modelID, Effort: "high"}); out.Status != statusCompleted {
			t.Fatalf("retry_zero_usage run = %+v", out)
		}

		// Failed in-run compaction must NOT clear tracked effort ("high"), so
		// switching to "low" in that turn still logs effort_changed=true.
		h.profile.TaskID = "op-compact-fail"
		if _, out := h.turn("compact_in_run_fail", RunSpec{ResumeID: sessionID, Model: modelID, Effort: "low"}); out.Status != statusCompleted {
			t.Fatalf("compact_in_run_fail run = %+v", out)
		}

		// Canceled in-run compaction must NOT clear tracked effort ("low"), so
		// switching to "high" still logs effort_changed=true.
		h.profile.TaskID = "op-compact-cancel"
		if _, out := h.turn("compact_in_run_cancel", RunSpec{ResumeID: sessionID, Model: modelID, Effort: "high"}); out.Status != statusCompleted {
			t.Fatalf("compact_in_run_cancel run = %+v", out)
		}

		// Succeeded in-run compaction clears tracked effort ("high"), so
		// switching to "low" right after logs effort_changed=false.
		h.profile.TaskID = "op-compact-ok"
		if _, out := h.turn("compact_in_run_ok", RunSpec{ResumeID: sessionID, Model: modelID, Effort: "low"}); out.Status != statusCompleted {
			t.Fatalf("compact_in_run_ok run = %+v", out)
		}

		// Subsequent turn confirms post-compaction effort ("low") was recorded,
		// so switching to "high" logs effort_changed=true.
		h.profile.TaskID = "op-post-in-run-compact"
		if _, out := h.turn("after-in-run-compact", RunSpec{ResumeID: sessionID, Model: modelID, Effort: "high"}); out.Status != statusCompleted {
			t.Fatalf("after-in-run-compact run = %+v", out)
		}

		records := parsePiKVCacheLogs(t, logs.String())
		type wantStep struct {
			opID    string
			effort  string
			changed bool
		}
		want := []wantStep{
			{opID: "op-run-1", effort: "low", changed: false},
			{opID: "op-run-2", effort: "high", changed: true},
			{opID: "op-run-3", effort: "high", changed: false},
			{opID: "op-no-kv", effort: "", changed: false},
			{opID: "op-after-no-kv", effort: "high", changed: false},
			{opID: "op-run-4", effort: "low", changed: false},
			{opID: "op-retry-zero", effort: "high", changed: true},
			{opID: "op-compact-fail", effort: "low", changed: true},
			{opID: "op-compact-cancel", effort: "high", changed: true},
			{opID: "op-compact-ok", effort: "low", changed: false},
			{opID: "op-post-in-run-compact", effort: "high", changed: true},
		}
		if len(records) != len(want) {
			t.Fatalf("records (%d) = %+v, want %d", len(records), records, len(want))
		}
		for i, w := range want {
			got := records[i]
			if got.OperationID != w.opID || got.ReasoningEffort != w.effort || got.EffortChanged != w.changed {
				t.Fatalf("record[%d] = {op:%q effort:%q changed:%v}, want %+v", i, got.OperationID, got.ReasoningEffort, got.EffortChanged, w)
			}
		}
	})

	t.Run("failed_and_nothing_to_compact_parked_compaction_preserve_effort", func(t *testing.T) {
		const modelID = "localmodels-library/fixture-model"

		for _, tc := range []struct {
			name        string
			extra       map[string]string
			wantOutcome string
		}{
			{
				name: "failed",
				extra: map[string]string{
					piResidentEmitKVMetaEnv:  "1",
					piResidentCompactModeEnv: "fail",
					"PI_CODING_AGENT_DIR":    piNewCompactableAgentDir(t),
				},
				wantOutcome: "failed",
			},
			{
				name: "nothing_to_compact",
				extra: map[string]string{
					piResidentEmitKVMetaEnv: "1",
				},
				wantOutcome: "nothing_to_compact",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h := piNewResidentHome(t, tc.extra)
				sessionID := "sess-compact-" + tc.name
				t.Cleanup(func() { piSessionKVEfforts.clear(h.sessionDir(sessionID)) })

				var logs piSyncBuffer
				h.profile.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
				h.profile.TaskID = "op-1"
				if _, out := h.turn("first", RunSpec{AssignSessionID: sessionID, Model: modelID, Effort: "low"}); out.Status != statusCompleted {
					t.Fatalf("run 1 = %+v", out)
				}

				parked := piTakeParkedForTest(t, h.profile.ContextKey)
				if res := parked.CompactWithPrepare(t.Context(), "", nil); res.Outcome != tc.wantOutcome {
					t.Fatalf("parked compact = %+v, want %q", res, tc.wantOutcome)
				}

				h.profile.TaskID = "op-2"
				if _, out := h.turn("second", RunSpec{ResumeID: sessionID, Model: modelID, Effort: "high"}); out.Status != statusCompleted {
					t.Fatalf("run 2 = %+v", out)
				}

				records := parsePiKVCacheLogs(t, logs.String())
				if len(records) != 2 {
					t.Fatalf("records = %+v, want 2", records)
				}
				if records[0].ReasoningEffort != "low" || records[0].EffortChanged {
					t.Fatalf("run 1 record = %+v, want low / false", records[0])
				}
				if records[1].ReasoningEffort != "high" || !records[1].EffortChanged {
					t.Fatalf("run 2 record = %+v, want high / true (non-compacted must not clear effort)", records[1])
				}
			})
		}
	})

	t.Run("one_shot_and_zero_usage_and_nil_kv_meta_do_not_pollute_session", func(t *testing.T) {
		now := time.Unix(1_700_000_000, 0)
		sessionDir := filepath.Join(t.TempDir(), "sess-isolated")
		t.Cleanup(func() { piSessionKVEfforts.clear(sessionDir) })

		var logs piSyncBuffer
		logger := slog.New(slog.NewJSONHandler(&logs, nil))

		runStep := func(oneShot bool, kvMeta map[string]any, inputTokens int) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			proc := &piProcess{sessionID: "sess-isolated", sessionDir: sessionDir, pending: map[string]chan piReply{}}
			turn := newPiTurn(ctx, cancel, proc, false, releaseFence{}, logger)
			turn.oneShot = oneShot
			turn.operationID = "op-step"
			if err := proc.bind(turn); err != nil {
				t.Fatal(err)
			}
			defer proc.unbind(turn)

			turn.apply(piDecodeEventFrame(t, map[string]any{"type": "agent_start"}), now)
			turn.apply(piDecodeEventFrame(t, map[string]any{"type": "turn_start", "turnIndex": 0}), now)
			if kvMeta != nil {
				statusText, err := json.Marshal(kvMeta)
				if err != nil {
					t.Fatal(err)
				}
				raw, err := json.Marshal(map[string]any{
					"type":       "extension_ui_request",
					"id":         "kv-status",
					"method":     "setStatus",
					"statusKey":  piKVCacheStatusKey,
					"statusText": string(statusText),
				})
				if err != nil {
					t.Fatal(err)
				}
				proc.answerDialog(raw)
			}
			turn.apply(piDecodeEventFrame(t, map[string]any{
				"type": "message_end",
				"message": map[string]any{
					"role":       "assistant",
					"provider":   "polystrata",
					"model":      "demo",
					"stopReason": "stop",
					"content":    []any{},
					"usage":      map[string]any{"input": inputTokens, "output": 10, "cacheRead": 0, "cacheWrite": 0},
				},
			}), now)
		}

		// 0. Rolling upgrade: empty reasoningEffort on fresh session does not seed store,
		// so the first non-empty effort ("low") still reports effort_changed=false.
		runStep(false, map[string]any{"turnIndex": 0, "reasoningEffort": ""}, 1000)
		// 1. Seed session with "low".
		runStep(false, map[string]any{"turnIndex": 0, "reasoningEffort": "low"}, 1000)
		// 2. oneShot turn on the same sessionDir with "high" logs effort_changed=false and never touches store.
		runStep(true, map[string]any{"turnIndex": 0, "reasoningEffort": "high"}, 1000)
		// 2b. oneShot compaction_end must never clear the session's tracked effort.
		{
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			proc := &piProcess{sessionID: "sess-isolated", sessionDir: sessionDir, pending: map[string]chan piReply{}}
			turn := newPiTurn(ctx, cancel, proc, false, releaseFence{}, logger)
			turn.oneShot = true
			turn.apply(piDecodeEventFrame(t, map[string]any{
				"type":      "compaction_end",
				"reason":    "threshold",
				"result":    map[string]any{"summary": "compacted"},
				"aborted":   false,
				"willRetry": false,
			}), now)
		}
		// 3. Zero-usage turn with "xhigh" emits no log and never touches store.
		runStep(false, map[string]any{"turnIndex": 0, "reasoningEffort": "xhigh"}, 0)
		// 4. Missing kvMeta turn emits empty effort, effort_changed=false, and never clobbers store.
		runStep(false, nil, 1000)
		// 4b. Empty reasoningEffort kvMeta turn emits empty effort, effort_changed=false, and never clobbers store.
		runStep(false, map[string]any{"turnIndex": 0, "reasoningEffort": "   "}, 1000)
		// 5. Regular turn with "low" still sees "low" => effort_changed=false.
		runStep(false, map[string]any{"turnIndex": 0, "reasoningEffort": "low"}, 1000)
		// 6. Regular turn with "off" ("none") sees "low" -> "none" => effort_changed=true.
		runStep(false, map[string]any{"turnIndex": 0, "reasoningEffort": "off"}, 1000)
		// 7. Regular turn with "high" sees "none" -> "high" => effort_changed=true.
		runStep(false, map[string]any{"turnIndex": 0, "reasoningEffort": "high"}, 1000)

		records := parsePiKVCacheLogs(t, logs.String())
		if len(records) != 8 {
			t.Fatalf("records (%d) = %+v, want 8", len(records), records)
		}
		want := []struct {
			effort  string
			changed bool
		}{
			{"", false},
			{"low", false},
			{"high", false},
			{"", false},
			{"", false},
			{"low", false},
			{"none", true},
			{"high", true},
		}
		for i, w := range want {
			if records[i].ReasoningEffort != w.effort || records[i].EffortChanged != w.changed {
				t.Fatalf("record[%d] = {effort:%q changed:%v}, want %+v", i, records[i].ReasoningEffort, records[i].EffortChanged, w)
			}
		}
	})

	t.Run("effort_store_path_cleaning_clear_and_lru_eviction_cap", func(t *testing.T) {
		store := newPiSessionKVEffortStore(2)

		// Empty and whitespace keys are no-ops.
		if store.observe("", "low") || store.observe("   ", "high") {
			t.Fatal("empty sessionDir must be a no-op returning false")
		}
		store.clear("")
		store.clear("   ")

		// Equivalent cleaned paths share one entry.
		dirA := filepath.Join(t.TempDir(), "a")
		dirB := filepath.Join(t.TempDir(), "b")
		dirC := filepath.Join(t.TempDir(), "c")
		if store.observe(dirA+string(filepath.Separator), "low") {
			t.Fatal("first observe on dirA must return false")
		}
		if !store.observe(" "+dirA+string(filepath.Separator)+"."+" ", "high") {
			t.Fatal("cleaned path variant of dirA with different effort must return true")
		}
		if store.observe(dirA, "high") {
			t.Fatal("same effort on dirA must return false")
		}

		// Fill to capacity=2 with dirB, then refresh dirA so dirB is oldest.
		if store.observe(dirB, "medium") {
			t.Fatal("first observe on dirB must return false")
		}
		if store.observe(dirA, "high") {
			t.Fatal("refreshing dirA with same effort must return false")
		}

		// Inserting dirC evicts oldest (dirB) and retains dirA.
		if store.observe(dirC, "low") {
			t.Fatal("first observe on dirC must return false")
		}
		if len(store.entries) != 2 {
			t.Fatalf("store len = %d, want 2", len(store.entries))
		}
		if !store.observe(dirA, "low") {
			t.Fatal("dirA should have been retained by LRU and report change high->low")
		}
		if store.observe(dirB, "high") {
			t.Fatal("dirB should have been evicted so re-observing returns false")
		}

		// Explicit clear removes key so next observation returns false.
		store.clear(dirB + string(filepath.Separator))
		if store.observe(dirB, "low") {
			t.Fatal("observe after clear must return false")
		}
	})
}
