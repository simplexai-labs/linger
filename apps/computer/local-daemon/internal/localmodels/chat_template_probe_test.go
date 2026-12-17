package localmodels

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

const testSparkMultiSystemTemplate = `{%- if not messages %}{{- raise_exception('No messages provided.') }}{%- endif %}` +
	`{%- macro render_content(content, context_name) %}{%- if content is string %}{{- content }}{%- endif %}{%- endmacro %}` +
	`{%- set ns = namespace(initial_system='') %}` +
	`{%- if messages[0].role == "system" %}{%- set ns.initial_system = render_content(messages[0].content, 'system') %}{%- endif %}` +
	`{{- '<|System|>\n' + ns.initial_system + '<|End|>' }}` +
	`{%- for message in messages %}` +
	`{%- if message.role == "system" %}` +
	`{#- The first system message was consumed by the initial block. -#}` +
	`{%- if not loop.first %}` +
	`{{- '<|System|>\n' + render_content(message.content, 'system') + '<|End|>' }}` +
	`{%- endif %}` +
	`{%- elif message.role == "user" %}` +
	`{{- '<|User|>' + render_content(message.content, 'user') + '<|End|>' }}` +
	`{%- endif %}` +
	`{%- endfor %}`

const testPatchedNanbeigeMultiSystemTemplate = `{%- macro visible_text(content) -%}{%- if content is string -%}{{- content }}{%- endif -%}{%- endmacro -%}` +
	`{%- if messages|length > 0 and messages[0].get('role', '') == 'system' %}` +
	`{{- '<|im_start|>system\n' + visible_text(messages[0].content) + '<|im_end|>\n' }}` +
	`{%- endif %}` +
	`{%- for message in messages[::-1] %}{%- if message.get('role', '') == "user" %}{%- set idx = loop.index0 %}{%- endif %}{%- endfor %}` +
	`{%- for message in messages %}` +
	`{%- set content = visible_text(message.content) %}` +
	`{%- if message.get('role', '') == "system" %}` +
	`{%- if not loop.first %}` +
	`{{- '<|im_start|>system\n' + content + '<|im_end|>\n' }}` +
	`{%- endif %}` +
	`{%- elif message.get('role', '') == "user" %}` +
	`{{- '<|im_start|>user\n' + content + '<|im_end|>\n' }}` +
	`{%- endif %}` +
	`{%- endfor %}`

const testUnpatchedNanbeigeSingleSystemTemplate = `{%- if messages[0].role == 'system' %}` +
	`{{- '<|im_start|>system\n' + messages[0].content + '<|im_end|>\n' }}` +
	`{%- endif %}` +
	`{%- for message in messages %}` +
	`{%- if message.role == "system" %}` +
	`{%- if not loop.first %}` +
	`{{- raise_exception('System message must be at the beginning.') }}` +
	`{%- endif %}` +
	`{%- elif message.role == "user" %}` +
	`{{- '<|im_start|>user\n' + message.content + '<|im_end|>\n' }}` +
	`{%- endif %}` +
	`{%- endfor %}`

const testQwen4LoopMultiSystemTemplate = `{{- '<|im_start|>system\nTools<|im_end|>\n' -}}` +
	`{%- for message in messages -%}` +
	`{%- set role = 'system' if message.get('role') == 'developer' else message.get('role') -%}` +
	`{%- if role in ('system', 'user') -%}` +
	`{{- '<|im_start|>' + role + '\n' + render_content(message.get('content')) + '<|im_end|>\n' -}}` +
	`{%- endif -%}` +
	`{%- endfor -%}`

const testMergedLeadingSystemTemplate = `{%- set sysns = namespace(count=0, text='') %}` +
	`{%- for message in messages %}` +
	`{%- if sysns.count == loop.index0 and (message.role == 'system' or message.role == 'developer') %}` +
	`{%- set sysns.text = sysns.text + message.content %}` +
	`{%- set sysns.count = sysns.count + 1 %}` +
	`{%- endif %}` +
	`{%- endfor %}` +
	`{%- set num_sys = sysns.count %}` +
	`{%- for message in messages %}` +
	`{%- if loop.index0 >= num_sys %}` +
	`{%- if message.role == "system" or message.role == "developer" %}` +
	`{{- '<|im_start|>system\n' + message.content + '<|im_end|>\n' }}` +
	`{%- endif %}` +
	`{%- endif %}` +
	`{%- endfor %}`

func TestSupportsMultiSystemMessagesFromTemplate(t *testing.T) {
	cases := []struct {
		name     string
		template string
		want     bool
	}{
		{
			name:     "Spark stock GGUF template renders non-first system messages",
			template: testSparkMultiSystemTemplate,
			want:     true,
		},
		{
			name:     "Patched Nanbeige template renders non-first system messages",
			template: testPatchedNanbeigeMultiSystemTemplate,
			want:     true,
		},
		{
			name:     "Qwen4 template renders each system message inside main loop",
			template: testQwen4LoopMultiSystemTemplate,
			want:     true,
		},
		{
			name: "Single combined condition for non-first system message",
			template: `{%- if messages[0].role == "system" %}{{- messages[0].content }}{%- endif %}` +
				`{%- for message in messages %}` +
				`{%- if message.role == "system" and not loop.first %}{{- '<|sys|>' + message.content }}{%- endif %}` +
				`{%- endfor %}`,
			want: true,
		},
		{
			name:     "Unpatched Nanbeige template raises on non-first system message",
			template: testUnpatchedNanbeigeSingleSystemTemplate,
			want:     false,
		},
		{
			name: "Strict single-system Qwen-style template only handles first system message",
			template: `{%- if messages[0]['role'] == 'system' %}{{- '<|im_start|>system\n' + messages[0]['content'] + '<|im_end|>\n' }}{%- endif %}` +
				`{%- for message in messages %}` +
				`{%- if message['role'] == 'user' %}{{- '<|im_start|>user\n' + message['content'] + '<|im_end|>\n' }}{%- endif %}` +
				`{%- endfor %}`,
			want: false,
		},
		{
			name: "Loop renders only loop.first system message and drops later ones",
			template: `{%- for message in messages %}` +
				`{%- if message.role == "system" %}{%- if loop.first %}{{- message.content }}{%- endif %}{%- endif %}` +
				`{%- endfor %}`,
			want: false,
		},
		{
			name: "Custom raise_exception inside non-first system branch fails closed",
			template: `{%- if messages[0].role == "system" %}{{- messages[0].content }}{%- endif %}` +
				`{%- for message in messages %}` +
				`{%- if message.role == "system" %}{%- if not loop.first %}{{- raise_exception('invalid role position') }}{%- endif %}{%- endif %}` +
				`{%- endfor %}`,
			want: false,
		},
		{
			name: "Empty non-first system branch fails closed instead of dropping content",
			template: `{%- if messages[0].role == "system" %}{{- messages[0].content }}{%- endif %}` +
				`{%- for message in messages %}` +
				`{%- if message.role == "system" %}{%- if not loop.first %}{%- endif %}{%- endif %}` +
				`{%- endfor %}`,
			want: false,
		},
		{
			name: "Commented-out non-first system branch is ignored",
			template: `{%- if messages[0].role == "system" %}{{- messages[0].content }}{%- endif %}` +
				`{# {%- for message in messages %}{%- if message.role == "system" %}{%- if not loop.first %}{{- message.content }}{%- endif %}{%- endif %}{%- endfor %} #}`,
			want: false,
		},
		{
			name:     "Template merging consecutive leading system messages stays unsplit",
			template: testMergedLeadingSystemTemplate,
			want:     false,
		},
		{
			name:     "Alternating user/assistant template rejects consecutive system messages",
			template: `{%- if (message.role == 'user') != (loop.index0 % 2 == 0) %}{{- raise_exception('Conversation roles must alternate user/assistant/user/assistant/...') }}{%- endif %}`,
			want:     false,
		},
		{
			name:     "Empty template fails closed",
			template: "",
			want:     false,
		},
		{
			name:     "Whitespace template fails closed",
			template: "   \n\t  ",
			want:     false,
		},
		{
			name: "Outer loop.first wrapping system branch fails closed",
			template: `{%- for message in messages %}
{%- if loop.first %}
{%- if message.role == 'system' %}
<|im_start|>system
{{ message.content }}<|im_end|>
{%- endif %}
{%- endif %}
{%- endfor %}`,
			want: false,
		},
		{
			name: "Outer else of loop.first rendering system branch is supported",
			template: `{%- for message in messages %}
{%- if loop.first %}
{%- if message.role == 'system' %}
<|im_start|>system
{{ message.content }}<|im_end|>
{%- endif %}
{%- else %}
{%- if message.role == 'system' %}
<|im_start|>system
{{ message.content }}<|im_end|>
{%- endif %}
{%- endif %}
{%- endfor %}`,
			want: true,
		},
		{
			name: "Benign content-presence guard inside system branch stays supported",
			template: `{%- for message in messages %}
{%- if message.role == 'system' %}
{%- if message.content is string %}
<|im_start|>system
{{ message.content }}<|im_end|>
{%- endif %}
{%- endif %}
{%- endfor %}`,
			want: true,
		},
		{
			name: "Inner loop.index0 < 1 guard fails closed",
			template: `{%- for message in messages %}
{%- if message.role == 'system' %}
{%- if loop.index0 < 1 %}
{{ message.content }}
{%- endif %}
{%- endif %}
{%- endfor %}`,
			want: false,
		},
		{
			name: "Inner loop.index <= 1 guard fails closed",
			template: `{%- for message in messages %}
{%- if message.role == 'system' %}
{%- if loop.index <= 1 %}
{{ message.content }}
{%- endif %}
{%- endif %}
{%- endfor %}`,
			want: false,
		},
		{
			name: "Inner not loop.index0 guard fails closed",
			template: `{%- for message in messages %}
{%- if message.role == 'system' %}
{%- if not loop.index0 %}
{{ message.content }}
{%- endif %}
{%- endif %}
{%- endfor %}`,
			want: false,
		},
		{
			name: "Inner namespace seen-system guard fails closed",
			template: `{%- set ns = namespace(seen_sys=false) %}
{%- for message in messages %}
{%- if message.role == 'system' %}
{%- if not ns.seen_sys %}
{%- set ns.seen_sys = true %}
{{ message.content }}
{%- endif %}
{%- endif %}
{%- endfor %}`,
			want: false,
		},
		{
			name: "Combined namespace seen-system guard fails closed",
			template: `{%- set ns = namespace(seen_sys=false) %}
{%- for message in messages %}
{%- if message.role == 'system' and not ns.seen_sys %}
{%- set ns.seen_sys = true %}
{{ message.content }}
{%- endif %}
{%- endfor %}`,
			want: false,
		},
		{
			name: "Outer namespace seen-system guard fails closed",
			template: `{%- set ns = namespace(seen_sys=false) %}
{%- for message in messages %}
{%- if not ns.seen_sys %}
{%- if message.role == 'system' %}
{%- set ns.seen_sys = true %}
{{ message.content }}
{%- endif %}
{%- endif %}
{%- endfor %}`,
			want: false,
		},
		{
			name: "Inner message == messages[0] guard fails closed",
			template: `{%- for message in messages %}
{%- if message.role == 'system' %}
{%- if message == messages[0] %}
{{ message.content }}
{%- endif %}
{%- endif %}
{%- endfor %}`,
			want: false,
		},
		{
			name: "Combined message == messages[0] guard fails closed",
			template: `{%- for message in messages %}
{%- if message.role == 'system' and message == messages[0] %}
{{ message.content }}
{%- endif %}
{%- endfor %}`,
			want: false,
		},
		{
			name: "Non-first system continue skips later system messages and fails closed",
			template: `{%- for message in messages %}
{%- if not loop.first and message.role == 'system' %}{% continue %}{% endif %}
{%- if message.role == 'system' %}{{ message.content }}{% endif %}
{%- endfor %}`,
			want: false,
		},
		{
			name: "System branch using break fails closed",
			template: `{%- for message in messages %}
{%- if not loop.first and message.role == 'system' %}{% break %}{% endif %}
{%- if message.role == 'system' %}{{ message.content }}{% endif %}
{%- endfor %}`,
			want: false,
		},
		{
			name: "System output referencing message.role without content fails closed",
			template: `{%- for message in messages %}
{%- if message.role == 'system' %}
{{ '<|warn|>' ~ message.role }}
{%- endif %}
{%- endfor %}`,
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := supportsMultiSystemMessagesFromTemplate(tc.template); got != tc.want {
				t.Fatalf("supportsMultiSystemMessagesFromTemplate() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLibrarySupportsMultiSystemMessagesFailClosedAndEviction(t *testing.T) {
	t.Run("probes llama.cpp template even when pi_spec already declares thinking_control", func(t *testing.T) {
		var propsHits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/props" {
				http.NotFound(w, r)
				return
			}
			propsHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"default_generation_settings": map[string]any{"n_ctx": 32768},
				"total_slots":                 2,
				"chat_template":               testSparkMultiSystemTemplate,
			})
		}))
		defer server.Close()

		fake := newFakeTool(t)
		row := loadedModelWithConcurrency(server.URL, "llama.cpp", 4)
		row["pi_spec"] = DirectPiModelSpec{
			Provider:        localPiProviderID(testModel),
			Model:           testModel,
			PiModel:         testPiModel,
			API:             "openai-completions",
			BaseURL:         server.URL + "/v1",
			ContextTokens:   32768,
			Efforts:         []string{"low", "high"},
			DefaultEffort:   "low",
			ThinkingControl: piThinkingControlReasoningEffortNone,
		}
		fake.write("status.json", status(row))

		lib := newProbeTestLibrary(t, fake, t.TempDir(), &recorder{})
		lib.progressInterval = 0
		snap := lib.Refresh(context.Background())

		gotRow := modelState(snap, testModel)
		if gotRow == nil || gotRow.State != "loaded" || gotRow.Concurrency == nil || *gotRow.Concurrency != 2 {
			t.Fatalf("refreshed row = %+v, want loaded with concurrency 2 from /props", gotRow)
		}
		if !lib.SupportsMultiSystemMessages(testPiModel) {
			t.Fatal("SupportsMultiSystemMessages = false, want true for Spark template on llama.cpp")
		}
		// One single /props round trip served both concurrency probing and multi-system classification.
		if hits := propsHits.Load(); hits != 1 {
			t.Fatalf("/props hits = %d, want 1", hits)
		}

		// Eviction on unload resets capability fail-closed.
		lib.markModelsUnloaded(map[string]struct{}{testModel: {}})
		if lib.SupportsMultiSystemMessages(testPiModel) {
			t.Fatal("SupportsMultiSystemMessages stayed true after unload")
		}
	})

	t.Run("old unpatched Nanbeige template stays false for 2x2 compatibility", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/props" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"default_generation_settings": map[string]any{"n_ctx": 32768},
				"total_slots":                 2,
				"chat_template":               testUnpatchedNanbeigeSingleSystemTemplate,
			})
		}))
		defer server.Close()

		fake := newFakeTool(t)
		row := loadedModelWithConcurrency(server.URL, "llama.cpp", 2)
		row["pi_spec"] = DirectPiModelSpec{
			Provider:      localPiProviderID(testModel),
			Model:         testModel,
			PiModel:       testPiModel,
			API:           "openai-completions",
			BaseURL:       server.URL + "/v1",
			ContextTokens: 32768,
			Efforts:       []string{"low", "high"},
		}
		fake.write("status.json", status(row))

		lib := newProbeTestLibrary(t, fake, t.TempDir(), &recorder{})
		lib.Refresh(context.Background())
		if lib.SupportsMultiSystemMessages(testPiModel) {
			t.Fatal("SupportsMultiSystemMessages = true for unpatched single-system template, want false")
		}
	})

	t.Run("non-llama engines and BYOK always fail closed to false", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v1/status":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"service":     "polystrata",
					"concurrency": map[string]any{"serving": 2},
				})
			case "/props":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"default_generation_settings": map[string]any{"n_ctx": 32768},
					"total_slots":                 2,
					"chat_template":               testSparkMultiSystemTemplate,
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		for _, engine := range []string{"polystrata", "mlx"} {
			t.Run(engine, func(t *testing.T) {
				fake := newFakeTool(t)
				row := loadedModelWithConcurrency(server.URL, engine, 1)
				row["pi_spec"] = DirectPiModelSpec{
					Provider:      localPiProviderID(testModel),
					Model:         testModel,
					PiModel:       testPiModel,
					API:           "openai-completions",
					BaseURL:       server.URL + "/v1",
					ContextTokens: 32768,
					Engine:        engine,
				}
				fake.write("status.json", status(row))

				lib := newProbeTestLibrary(t, fake, t.TempDir(), &recorder{})
				lib.Refresh(context.Background())
				if lib.SupportsMultiSystemMessages(testPiModel) {
					t.Fatalf("SupportsMultiSystemMessages = true for %s engine, want false", engine)
				}
				if lib.SupportsMultiSystemMessages("localmodels-byok/demo") {
					t.Fatal("SupportsMultiSystemMessages = true for BYOK model, want false")
				}
			})
		}
	})

	t.Run("BootstrapDiskFastPath probes multi-system support for non-reasoning llama.cpp specs", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/health":
				w.WriteHeader(http.StatusOK)
			case "/props":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"chat_template": testPatchedNanbeigeMultiSystemTemplate,
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		fake := newFakeTool(t)
		deployDir := filepath.Join(t.TempDir(), "deploy")
		if err := os.MkdirAll(deployDir, 0o700); err != nil {
			t.Fatal(err)
		}
		const piModel = "localmodels-lib-nanbeige/nanbeige"
		rec := makeDiskModelRecord("nanbeige:Q4_K_M", "loaded", piModel, server.URL+"/v1", "nanbeige", deployDir)
		rec["pi_spec"] = DirectPiModelSpec{
			Provider:      "localmodels-lib-nanbeige",
			Model:         "nanbeige",
			PiModel:       piModel,
			API:           "openai-completions",
			BaseURL:       server.URL + "/v1",
			ContextTokens: 32768,
			Engine:        "llama.cpp",
		}
		writeDiskModelRecord(t, fake.state, "nanbeige.json", rec)

		lib := New(Options{Tool: &fake.tool})
		defer lib.Close()
		lib.healthCheck = gatewayAnswers
		lib.BootstrapDiskFastPath(context.Background())

		if !lib.SupportsMultiSystemMessages(piModel) {
			t.Fatal("BootstrapDiskFastPath did not enable SupportsMultiSystemMessages for patched Nanbeige template")
		}

		lib.resetStateAfterStop(fake.state)
		if lib.SupportsMultiSystemMessages(piModel) {
			t.Fatal("resetStateAfterStop did not clear SupportsMultiSystemMessages")
		}
		_ = wire.LocalModel{}
	})
}

func TestLibraryLlamaPropsCacheNeverPoisonsDifferentModelOnSamePort(t *testing.T) {
	var propsHits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/props" {
			http.NotFound(w, r)
			return
		}
		propsHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		// The live server now serves Model B (unpatched single-system template with
		// reasoning_effort control).
		_ = json.NewEncoder(w).Encode(map[string]any{
			"default_generation_settings": map[string]any{"n_ctx": 32768},
			"total_slots":                 2,
			"chat_template":               testUnpatchedNanbeigeSingleSystemTemplate + `{% if reasoning_effort == "none" %}{% endif %}`,
		})
	}))
	defer server.Close()

	fake := newFakeTool(t)
	lib := newProbeTestLibrary(t, fake, t.TempDir(), &recorder{})

	const (
		modelAID   = "spark-x2.6-4b:Q4_K_M"
		modelAPi   = "localmodels-lib-spark/spark"
		modelBID   = "nanbeige-4.3-3b:Q4_K_M"
		modelBProv = "localmodels-lib-nanbeige-4-3-3b-q4-k-m"
		modelBPi   = modelBProv + "/nanbeige"
	)
	specB := DirectPiModelSpec{
		Provider:      modelBProv,
		Model:         "nanbeige",
		PiModel:       modelBPi,
		API:           "openai-completions",
		BaseURL:       server.URL + "/v1",
		ContextTokens: 32768,
		Efforts:       []string{"low", "high"},
		DefaultEffort: "low",
		Engine:        "llama.cpp",
	}

	// Simulate Model A still cached in l.llamaProps on the same loopback port
	// when Model B takes over that port before reconcileProbes prunes Model A.
	lib.mu.Lock()
	lib.llamaProps[modelAID] = llamaPropsResult{
		target:              probeTarget{baseURL: server.URL},
		piModel:             modelAPi,
		servedModel:         "spark",
		slots:               4,
		hasResult:           true,
		thinkingControl:     piThinkingControlQwenChatTemplate,
		supportsMultiSystem: true,
	}
	lib.specs = []DirectPiModelSpec{specB}
	stopGen := lib.stopGen
	lib.mu.Unlock()

	if lib.SupportsMultiSystemMessages(modelBPi) {
		t.Fatal("SupportsMultiSystemMessages(modelB) = true from stale Model A /props cache on same port, want false")
	}

	enriched := lib.enrichLocalSpecsThinkingControl(context.Background(), []DirectPiModelSpec{specB}, stopGen)
	if len(enriched) != 1 {
		t.Fatalf("len(enriched) = %d, want 1", len(enriched))
	}
	if propsHits.Load() != 1 {
		t.Fatalf("/props hits for Model B = %d, want 1 (must not reuse Model A cache)", propsHits.Load())
	}
	if enriched[0].ThinkingControl == piThinkingControlQwenChatTemplate {
		t.Fatalf("enriched ThinkingControl = %q, must not inherit Model A's qwen_chat_template", enriched[0].ThinkingControl)
	}
	if lib.SupportsMultiSystemMessages(modelBPi) {
		t.Fatal("SupportsMultiSystemMessages(modelB) = true after probing unpatched Nanbeige, want false")
	}

	// Verify cancelProbeLocked and evictThinkingControlsForModelLocked evict
	// stale l.llamaProps entries sharing the same endpoint root.
	lib.mu.Lock()
	lib.llamaProps[modelAID] = llamaPropsResult{
		target:              probeTarget{baseURL: server.URL},
		piModel:             modelAPi,
		servedModel:         "spark",
		hasResult:           true,
		supportsMultiSystem: true,
	}
	lib.llamaPropsGenerations[modelAID] = 1
	lib.cancelProbeLocked(modelBID)
	_, stillPresentAfterCancel := lib.llamaProps[modelAID]
	genAfterCancel := lib.llamaPropsGenerations[modelAID]
	lib.mu.Unlock()
	if stillPresentAfterCancel {
		t.Fatal("cancelProbeLocked did not evict stale l.llamaProps entry sharing the endpoint root")
	}
	if genAfterCancel != 2 {
		t.Fatalf("llamaPropsGenerations[modelA] = %d, want 2 after endpoint-root eviction", genAfterCancel)
	}

	lib.mu.Lock()
	lib.llamaProps[modelAID] = llamaPropsResult{
		target:              probeTarget{baseURL: server.URL},
		piModel:             modelAPi,
		servedModel:         "spark",
		hasResult:           true,
		supportsMultiSystem: true,
	}
	lib.evictThinkingControlsForModelLocked(modelBID)
	_, stillPresentAfterEvict := lib.llamaProps[modelAID]
	lib.mu.Unlock()
	if stillPresentAfterEvict {
		t.Fatal("evictThinkingControlsForModelLocked did not evict stale l.llamaProps entry sharing the endpoint root")
	}
}
