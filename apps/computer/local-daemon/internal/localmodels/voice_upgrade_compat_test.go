package localmodels

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func ttsInt8CatalogStatusDoc(toolVersion, baseURL, keyFile, state string, activeModel any) map[string]any {
	return map[string]any{
		"schema":       ttsStatusSchema,
		"tool_version": toolVersion,
		"observed_at":  "2026-12-05T00:00:00Z",
		"config": map[string]any{
			"model_id":            "kokoro-v1.0-int8",
			"voice":               "af_heart",
			"speed":               1.0,
			"response_format":     "wav",
			"use_gpu":             false,
			"keep_loaded_seconds": 600,
			"language":            "auto",
		},
		"runtime": map[string]any{
			"running":                baseURL != "",
			"state":                  state,
			"base_url":               nilIfEmpty(baseURL),
			"key_file":               nilIfEmpty(keyFile),
			"active_model":           activeModel,
			"default_voice":          "af_heart",
			"engine":                 "onnxruntime",
			"requested_device":       "cpu",
			"effective_device":       "cpu",
			"vram_used_bytes":        0,
			"ram_used_bytes":         128 << 20,
			"keep_loaded_seconds":    600,
			"idle_remaining_seconds": 500,
			"active_sessions":        0,
		},
		"models": []any{
			map[string]any{
				"id":                  "kokoro-v1.0-int8",
				"name":                "Kokoro v1.0 INT8",
				"engine":              "onnxruntime",
				"languages":           []string{"zh", "en"},
				"language_count":      2,
				"default_voice":       "zf_xiaoyi",
				"voice_count":         2,
				"voices":              []any{map[string]any{"id": "af_heart", "name": "Heart", "language": "en", "gender": "female"}},
				"sample_rate":         24000,
				"streaming":           true,
				"supports_clone":      false,
				"license":             "Apache-2.0",
				"disk_size_bytes":     135251465,
				"vram_estimate_bytes": 0,
				"ram_estimate_bytes":  1342177280,
				"gpu_supported":       false,
				"state":               "idle",
				"active":              false,
			},
		},
	}
}

func TestTtsSelfHealsStaleSidecarOnCatalogKnownModelUnknown(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "tts-api-key")
	writeSidecarAPIKeyFile(t, keyFile, "tts-secret")

	var staleShutdowns atomic.Int32
	var staleSynthHits atomic.Int32
	var staleConfigHits atomic.Int32
	var staleServer *httptest.Server
	var staleClosed atomic.Bool

	staleServer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if staleClosed.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/health":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","state":"standby"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/tts/shutdown":
			staleShutdowns.Add(1)
			staleClosed.Store(true)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"state":"stopped"}`))
			go staleServer.Close()
		case r.Method == http.MethodPost && r.URL.Path == "/v1/audio/speech":
			staleSynthHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":"MODEL_UNKNOWN","message":"unknown tts model: kokoro-v1.0-int8"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/tts/config":
			staleConfigHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":"MODEL_UNKNOWN","message":"unknown tts model: kokoro-v1.0-int8"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer staleServer.Close()

	var freshSynthHits atomic.Int32
	var freshStreamHits atomic.Int32
	var freshConfigHits atomic.Int32
	var freshServer *httptest.Server
	freshServer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/health":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","state":"standby","tool_version":"0.1.0.dev113"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/audio/speech":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["model"] != "kokoro-v1.0-int8" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"code":"MODEL_UNKNOWN","message":"unknown tts model"}}`))
				return
			}
			if stream, _ := body["stream"].(bool); stream {
				freshStreamHits.Add(1)
				w.Header().Set("Content-Type", "audio/pcm")
				w.Header().Set("X-TTS-Sample-Rate", "24000")
				w.Header().Set("X-TTS-Effective-Device", "cpu")
				_, _ = w.Write([]byte{1, 0, 2, 0, 3, 0, 4, 0})
				return
			}
			freshSynthHits.Add(1)
			w.Header().Set("Content-Type", "audio/wav")
			w.Header().Set("X-TTS-Sample-Rate", "24000")
			w.Header().Set("X-TTS-Effective-Device", "cpu")
			_, _ = w.Write([]byte("RIFFfakewav"))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/tts/config":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["model_id"] != "kokoro-v1.0-int8" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"code":"MODEL_UNKNOWN","message":"unknown tts model"}}`))
				return
			}
			freshConfigHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"running":             true,
				"state":               "standby",
				"base_url":            freshServer.URL,
				"key_file":            keyFile,
				"default_voice":       "af_heart",
				"requested_device":    "cpu",
				"keep_loaded_seconds": 600,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer freshServer.Close()

	// 1. Batch Synthesize recycles stale sidecar and retries once.
	fake := newFakeTool(t)
	fake.write("tts-status.json", ttsInt8CatalogStatusDoc("0.1.0.dev113", staleServer.URL, keyFile, "standby", nil))
	fake.write("tts-start.json", map[string]any{
		"schema":   ttsRuntimeSchema,
		"base_url": freshServer.URL,
		"key_file": keyFile,
	})
	lib := NewTts(TtsOptions{
		Tool:         &fake.tool,
		Environment:  fakeSpeechEnv(),
		JobDirectory: filepath.Join(t.TempDir(), "jobs"),
	})
	defer lib.Close()

	if snap := lib.Refresh(context.Background()); !snap.Available {
		t.Fatalf("expected available TTS snapshot, got %+v", snap)
	}
	res, err := lib.Synthesize(context.Background(), TtsSynthesizeRequest{
		Input:   "hello",
		ModelID: "kokoro-v1.0-int8",
		Voice:   "af_heart",
	})
	if err != nil {
		t.Fatalf("Synthesize after self-heal failed: %v", err)
	}
	if res.AudioWavBase64 == "" || staleShutdowns.Load() != 1 || freshSynthHits.Load() != 1 {
		t.Fatalf("unexpected synthesize self-heal counts: audio=%q shutdowns=%d fresh=%d",
			res.AudioWavBase64, staleShutdowns.Load(), freshSynthHits.Load())
	}

	// 2. Genuinely unknown model ID must NOT recycle or restart the fresh sidecar.
	callsBefore := len(nonEmptyCalls(fake.calls()))
	_, err = lib.Synthesize(context.Background(), TtsSynthesizeRequest{
		Input:   "hello",
		ModelID: "nonexistent-tts-model",
	})
	var ttsErr *TtsSynthesizeError
	if !errors.As(err, &ttsErr) || ttsErr.Code != "MODEL_UNKNOWN" {
		t.Fatalf("expected MODEL_UNKNOWN for unknown model, got %v", err)
	}
	if got := len(nonEmptyCalls(fake.calls())); got != callsBefore {
		t.Fatalf("unknown model triggered unexpected CLI restart: before=%d after=%d calls=%v", callsBefore, got, fake.calls())
	}

	// 3. SynthesizeStream recycles stale sidecar before emitting any chunk and succeeds.
	var streamStaleShutdowns atomic.Int32
	var streamStale *httptest.Server
	streamStale = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/health":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","state":"standby"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/tts/shutdown":
			streamStaleShutdowns.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"state":"stopped"}`))
			go streamStale.Close()
		case r.Method == http.MethodPost && r.URL.Path == "/v1/audio/speech":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":"MODEL_UNKNOWN","message":"unknown tts model: kokoro-v1.0-int8"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer streamStale.Close()

	fake2 := newFakeTool(t)
	fake2.write("tts-status.json", ttsInt8CatalogStatusDoc("0.1.0.dev113", streamStale.URL, keyFile, "standby", nil))
	fake2.write("tts-start.json", map[string]any{
		"schema":   ttsRuntimeSchema,
		"base_url": freshServer.URL,
		"key_file": keyFile,
	})
	lib2 := NewTts(TtsOptions{
		Tool:         &fake2.tool,
		Environment:  fakeSpeechEnv(),
		JobDirectory: filepath.Join(t.TempDir(), "jobs"),
	})
	defer lib2.Close()
	if snap := lib2.Refresh(context.Background()); !snap.Available {
		t.Fatalf("expected available snapshot for stream test, got %+v", snap)
	}
	var chunks int
	_, err = lib2.SynthesizeStream(context.Background(), TtsSynthesizeRequest{
		Input:          "stream hello",
		ModelID:        "kokoro-v1.0-int8",
		Voice:          "af_heart",
		ResponseFormat: "pcm",
	}, func(_ TtsStreamMeta, pcm []byte) error {
		if len(pcm) > 0 {
			chunks++
		}
		return nil
	})
	if err != nil {
		t.Fatalf("SynthesizeStream after self-heal failed: %v", err)
	}
	if chunks == 0 || streamStaleShutdowns.Load() != 1 || freshStreamHits.Load() != 1 {
		t.Fatalf("unexpected stream self-heal state: chunks=%d shutdowns=%d fresh=%d",
			chunks, streamStaleShutdowns.Load(), freshStreamHits.Load())
	}

	// 4. tryDirectConfigure recycles stale sidecar on catalog-known MODEL_UNKNOWN and retries once.
	var cfgStaleShutdowns atomic.Int32
	var cfgStale *httptest.Server
	cfgStale = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/health":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","state":"standby"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/tts/shutdown":
			cfgStaleShutdowns.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"state":"stopped"}`))
			go cfgStale.Close()
		case r.Method == http.MethodPost && r.URL.Path == "/v1/tts/config":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":"MODEL_UNKNOWN","message":"unknown tts model: kokoro-v1.0-int8"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer cfgStale.Close()

	fake3 := newFakeTool(t)
	fake3.write("tts-status.json", ttsInt8CatalogStatusDoc("0.1.0.dev113", cfgStale.URL, keyFile, "standby", nil))
	fake3.write("tts-start.json", map[string]any{
		"schema":   ttsRuntimeSchema,
		"base_url": freshServer.URL,
		"key_file": keyFile,
	})
	lib3 := NewTts(TtsOptions{
		Tool:         &fake3.tool,
		Environment:  fakeSpeechEnv(),
		JobDirectory: filepath.Join(t.TempDir(), "jobs"),
	})
	defer lib3.Close()
	if snap := lib3.Refresh(context.Background()); !snap.Available {
		t.Fatalf("expected available snapshot for configure test, got %+v", snap)
	}
	ref, answered := lib3.Act(context.Background(), TtsAction{
		Name:  TtsActionConfigure,
		Model: "kokoro-v1.0-int8",
		Voice: "af_heart",
	}, time.Now().Add(5*time.Second))
	if !answered || ref != nil {
		t.Fatalf("configure after self-heal failed: answered=%v ref=%+v", answered, ref)
	}
	if cfgStaleShutdowns.Load() != 1 || freshConfigHits.Load() != 1 {
		t.Fatalf("unexpected configure self-heal counts: shutdowns=%d fresh=%d", cfgStaleShutdowns.Load(), freshConfigHits.Load())
	}

	// Unknown model configure must return MODEL_UNKNOWN without recycling fresh sidecar.
	cfgCallsBefore := len(nonEmptyCalls(fake3.calls()))
	ref, answered = lib3.Act(context.Background(), TtsAction{
		Name:  TtsActionConfigure,
		Model: "nonexistent-tts-model",
	}, time.Now().Add(5*time.Second))
	if !answered || ref == nil || ref.Code != "MODEL_UNKNOWN" {
		t.Fatalf("expected MODEL_UNKNOWN refusal for unknown configure model, got answered=%v ref=%+v", answered, ref)
	}
	if got := len(nonEmptyCalls(fake3.calls())); got != cfgCallsBefore {
		t.Fatalf("unknown model configure triggered unexpected CLI restart: before=%d after=%d", cfgCallsBefore, got)
	}
}

func TestSpeechSelfHealsStaleSidecarOnCatalogKnownModelUnknown(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "speech-api-key")
	writeSidecarAPIKeyFile(t, keyFile, "speech-secret")

	var staleShutdowns atomic.Int32
	var staleServer *httptest.Server
	staleServer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/health":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","state":"standby"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/speech/shutdown":
			staleShutdowns.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"state":"stopped"}`))
			go staleServer.Close()
		case r.Method == http.MethodPost && r.URL.Path == "/v1/audio/transcriptions":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":"MODEL_UNKNOWN","message":"unknown speech model: sensevoice-small"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/speech/config":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":"MODEL_UNKNOWN","message":"unknown speech model: sensevoice-small"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer staleServer.Close()

	var freshTranscribeHits atomic.Int32
	var freshConfigHits atomic.Int32
	var freshServer *httptest.Server
	freshServer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/health":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","state":"standby","tool_version":"0.1.0.dev113"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/audio/transcriptions":
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if r.FormValue("model") != "sensevoice-small" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"code":"MODEL_UNKNOWN","message":"unknown speech model"}}`))
				return
			}
			freshTranscribeHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"text":"recovered","language":"en","effective_device":"cpu"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/speech/config":
			freshConfigHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"running":             true,
				"state":               "standby",
				"base_url":            freshServer.URL,
				"key_file":            keyFile,
				"requested_device":    "cpu",
				"keep_loaded_seconds": 900,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer freshServer.Close()

	fake := newFakeTool(t)
	statusDoc := speechCatalogStatusDoc(staleServer.URL, keyFile, "standby", nil)
	statusDoc["tool_version"] = "0.1.0.dev113"
	fake.write("speech-status.json", statusDoc)
	fake.write("speech-start.json", map[string]any{
		"schema":   speechRuntimeSchema,
		"base_url": freshServer.URL,
		"key_file": keyFile,
	})
	lib := NewSpeech(SpeechOptions{
		Tool:         &fake.tool,
		Environment:  fakeSpeechEnv(),
		JobDirectory: filepath.Join(t.TempDir(), "jobs"),
	})
	defer lib.Close()

	if snap := lib.Refresh(context.Background()); !snap.Available {
		t.Fatalf("expected available speech snapshot, got %+v", snap)
	}
	res, err := lib.Transcribe(context.Background(), SpeechTranscribeRequest{
		AudioWavBase64: base64.StdEncoding.EncodeToString([]byte("RIFFfake")),
		ModelID:        "sensevoice-small",
	})
	if err != nil {
		t.Fatalf("Transcribe after self-heal failed: %v", err)
	}
	if res.Text != "recovered" || staleShutdowns.Load() != 1 || freshTranscribeHits.Load() != 1 {
		t.Fatalf("unexpected speech self-heal state: text=%q shutdowns=%d fresh=%d",
			res.Text, staleShutdowns.Load(), freshTranscribeHits.Load())
	}

	// Unknown model ID must NOT trigger a restart.
	callsBefore := len(nonEmptyCalls(fake.calls()))
	_, err = lib.Transcribe(context.Background(), SpeechTranscribeRequest{
		AudioWavBase64: base64.StdEncoding.EncodeToString([]byte("RIFFfake")),
		ModelID:        "nonexistent-stt-model",
	})
	var sttErr *SpeechTranscribeError
	if !errors.As(err, &sttErr) || sttErr.Code != "MODEL_UNKNOWN" {
		t.Fatalf("expected MODEL_UNKNOWN for unknown speech model, got %v", err)
	}
	if got := len(nonEmptyCalls(fake.calls())); got != callsBefore {
		t.Fatalf("unknown speech model triggered unexpected CLI restart: before=%d after=%d", callsBefore, got)
	}

	// Configure self-heal on fresh SpeechLibrary pointing to stale sidecar.
	var cfgShutdowns atomic.Int32
	var cfgStale *httptest.Server
	cfgStale = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/health":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","state":"standby"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/speech/shutdown":
			cfgShutdowns.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"state":"stopped"}`))
			go cfgStale.Close()
		case r.Method == http.MethodPost && r.URL.Path == "/v1/speech/config":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":"MODEL_UNKNOWN","message":"unknown speech model: sensevoice-small"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer cfgStale.Close()

	fake2 := newFakeTool(t)
	fake2.write("speech-status.json", speechCatalogStatusDoc(cfgStale.URL, keyFile, "standby", nil))
	fake2.write("speech-start.json", map[string]any{
		"schema":   speechRuntimeSchema,
		"base_url": freshServer.URL,
		"key_file": keyFile,
	})
	lib2 := NewSpeech(SpeechOptions{
		Tool:         &fake2.tool,
		Environment:  fakeSpeechEnv(),
		JobDirectory: filepath.Join(t.TempDir(), "jobs"),
	})
	defer lib2.Close()
	if snap := lib2.Refresh(context.Background()); !snap.Available {
		t.Fatalf("expected available speech snapshot, got %+v", snap)
	}
	ref, answered := lib2.Act(context.Background(), SpeechAction{
		Name:  SpeechActionConfigure,
		Model: "sensevoice-small",
	}, time.Now().Add(5*time.Second))
	if !answered || ref != nil {
		t.Fatalf("speech configure self-heal failed: answered=%v ref=%+v", answered, ref)
	}
	if cfgShutdowns.Load() != 1 || freshConfigHits.Load() != 1 {
		t.Fatalf("unexpected speech configure self-heal counts: shutdowns=%d fresh=%d", cfgShutdowns.Load(), freshConfigHits.Load())
	}
}

func TestSidecarHealthToolVersionCheckRecyclesMismatchAndPreservesUnversioned(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "sidecar-key")
	writeSidecarAPIKeyFile(t, keyFile, "secret-token")

	t.Run("empty tool_version never spuriously recycles", func(t *testing.T) {
		var shutdowns atomic.Int32
		unversioned := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/health":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"status":"ok","state":"standby"}`))
			case "/v1/tts/shutdown":
				shutdowns.Add(1)
				_, _ = w.Write([]byte(`{"ok":true,"state":"stopped"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer unversioned.Close()

		fake := newFakeTool(t)
		fake.write("tts-status.json", ttsInt8CatalogStatusDoc("0.1.0.dev111", unversioned.URL, keyFile, "standby", nil))
		lib := NewTts(TtsOptions{
			Tool:         &fake.tool,
			Environment:  fakeSpeechEnv(),
			JobDirectory: filepath.Join(t.TempDir(), "jobs"),
		})
		defer lib.Close()
		lib.Refresh(context.Background())
		callsBefore := len(nonEmptyCalls(fake.calls()))

		baseURL, _, err := lib.ensureSidecar(context.Background(), false)
		if err != nil {
			t.Fatalf("ensureSidecar failed: %v", err)
		}
		if baseURL != unversioned.URL || shutdowns.Load() != 0 || len(nonEmptyCalls(fake.calls())) != callsBefore {
			t.Fatalf("unversioned sidecar was recycled unexpectedly: url=%q shutdowns=%d calls=%v", baseURL, shutdowns.Load(), fake.calls())
		}
	})

	t.Run("mismatched tool_version recycles TTS sidecar", func(t *testing.T) {
		var oldShutdowns atomic.Int32
		var oldServer *httptest.Server
		oldServer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/health":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"status":"ok","state":"standby","tool_version":"0.1.0.dev112"}`))
			case "/v1/tts/shutdown":
				oldShutdowns.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"ok":true,"state":"stopped"}`))
				go oldServer.Close()
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer oldServer.Close()

		newServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/health" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"status":"ok","state":"standby","tool_version":"0.1.0.dev113"}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer newServer.Close()

		fake := newFakeTool(t)
		fake.write("tts-status.json", ttsInt8CatalogStatusDoc("0.1.0.dev113", oldServer.URL, keyFile, "standby", nil))
		fake.write("tts-start.json", map[string]any{
			"schema":   ttsRuntimeSchema,
			"base_url": newServer.URL,
			"key_file": keyFile,
		})
		lib := NewTts(TtsOptions{
			Tool:         &fake.tool,
			Environment:  fakeSpeechEnv(),
			JobDirectory: filepath.Join(t.TempDir(), "jobs"),
		})
		defer lib.Close()
		lib.Refresh(context.Background())

		baseURL, _, err := lib.ensureSidecar(context.Background(), false)
		if err != nil {
			t.Fatalf("ensureSidecar failed on mismatch recycle: %v", err)
		}
		if baseURL != newServer.URL || oldShutdowns.Load() != 1 {
			t.Fatalf("expected recycle to %q (shutdowns=1), got %q (shutdowns=%d)", newServer.URL, baseURL, oldShutdowns.Load())
		}
	})

	t.Run("mismatched tool_version recycles Speech sidecar", func(t *testing.T) {
		var oldShutdowns atomic.Int32
		var oldServer *httptest.Server
		oldServer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/health":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"status":"ok","state":"standby","tool_version":"0.1.0.dev112"}`))
			case "/v1/speech/shutdown":
				oldShutdowns.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"ok":true,"state":"stopped"}`))
				go oldServer.Close()
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer oldServer.Close()

		newServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/health" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"status":"ok","state":"standby","tool_version":"0.1.0.dev113"}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer newServer.Close()

		fake := newFakeTool(t)
		doc := speechCatalogStatusDoc(oldServer.URL, keyFile, "standby", nil)
		doc["tool_version"] = "0.1.0.dev113"
		fake.write("speech-status.json", doc)
		fake.write("speech-start.json", map[string]any{
			"schema":   speechRuntimeSchema,
			"base_url": newServer.URL,
			"key_file": keyFile,
		})
		lib := NewSpeech(SpeechOptions{
			Tool:         &fake.tool,
			Environment:  fakeSpeechEnv(),
			JobDirectory: filepath.Join(t.TempDir(), "jobs"),
		})
		defer lib.Close()
		lib.Refresh(context.Background())

		baseURL, _, err := lib.ensureSidecar(context.Background(), false)
		if err != nil {
			t.Fatalf("speech ensureSidecar failed on mismatch recycle: %v", err)
		}
		if baseURL != newServer.URL || oldShutdowns.Load() != 1 {
			t.Fatalf("expected speech recycle to %q (shutdowns=1), got %q (shutdowns=%d)", newServer.URL, baseURL, oldShutdowns.Load())
		}
	})
}

func TestCleanupRetiredKokoroV11SafetyAndGuards(t *testing.T) {
	setupOrphanedFiles := func(t *testing.T, baseDir, stateDir string) (weightsDir, sharedVenv, int8Dir, modelRecord, jobJSON, jobPID, jobCancel string) {
		t.Helper()
		weightsDir = filepath.Join(baseDir, "tts", retiredKokoroV11ModelID)
		sharedVenv = filepath.Join(baseDir, "frontends", "speech-sv")
		int8Dir = filepath.Join(baseDir, "tts", kokoroInt8ModelID)
		for _, dir := range []string{weightsDir, sharedVenv, int8Dir, filepath.Join(stateDir, "tts", "models"), filepath.Join(stateDir, "tts", "jobs")} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(weightsDir, "model.onnx"), []byte("old-weights"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sharedVenv, "pyvenv.cfg"), []byte("shared-stt-venv"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(int8Dir, "model.onnx"), []byte("new-int8-weights"), 0o600); err != nil {
			t.Fatal(err)
		}
		modelRecord = filepath.Join(stateDir, "tts", "models", retiredKokoroV11ModelID+".json")
		jobJSON = filepath.Join(stateDir, "tts", "jobs", retiredKokoroV11ModelID+".json")
		jobPID = filepath.Join(stateDir, "tts", "jobs", retiredKokoroV11ModelID+".pid")
		jobCancel = filepath.Join(stateDir, "tts", "jobs", retiredKokoroV11ModelID+".cancel")
		for _, f := range []string{modelRecord, jobJSON, jobCancel} {
			if err := os.WriteFile(f, []byte(`{"id":"kokoro-v1.1-zh"}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(jobPID, []byte("99999999\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}

	t.Run("removes orphaned weights and metadata while preserving shared speech-sv venv", func(t *testing.T) {
		fake := newFakeTool(t)
		weightsDir, sharedVenv, int8Dir, modelRecord, jobJSON, jobPID, jobCancel := setupOrphanedFiles(t, fake.tool.BaseDirectory, fake.tool.StateDirectory)
		fake.write("tts-status.json", ttsInt8CatalogStatusDoc("0.1.0.dev111", "", "", "stopped", nil))

		lib := NewTts(TtsOptions{
			Tool:         &fake.tool,
			Environment:  fakeSpeechEnv(),
			JobDirectory: filepath.Join(t.TempDir(), "jobs"),
		})
		defer lib.Close()

		lib.Refresh(context.Background())

		for _, removed := range []string{weightsDir, modelRecord, jobJSON, jobPID, jobCancel} {
			if _, err := os.Lstat(removed); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected %s to be removed, stat err=%v", removed, err)
			}
		}
		if _, err := os.Stat(filepath.Join(sharedVenv, "pyvenv.cfg")); err != nil {
			t.Fatalf("shared frontends/speech-sv venv must be preserved: %v", err)
		}
		if _, err := os.Stat(filepath.Join(int8Dir, "model.onnx")); err != nil {
			t.Fatalf("kokoro-v1.0-int8 weights must be preserved: %v", err)
		}
		// Idempotent second run succeeds cleanly.
		if !lib.cleanupRetiredKokoroV11(nil) {
			t.Fatalf("expected idempotent cleanup to return true")
		}
	})

	t.Run("preserves kokoro-v1.1-zh weights when older kit catalog still lists it", func(t *testing.T) {
		fake := newFakeTool(t)
		weightsDir, _, _, modelRecord, _, _, _ := setupOrphanedFiles(t, fake.tool.BaseDirectory, fake.tool.StateDirectory)
		// Pre-cutover kit catalog still offers kokoro-v1.1-zh (idle/stopped).
		fake.write("tts-status.json", ttsCatalogStatusDoc("", "", "stopped", nil))

		lib := NewTts(TtsOptions{
			Tool:         &fake.tool,
			Environment:  fakeSpeechEnv(),
			JobDirectory: filepath.Join(t.TempDir(), "jobs"),
		})
		defer lib.Close()

		lib.Refresh(context.Background())
		if _, err := os.Stat(weightsDir); err != nil {
			t.Fatalf("expected kokoro-v1.1-zh weights preserved while catalog still lists it: %v", err)
		}
		if _, err := os.Stat(modelRecord); err != nil {
			t.Fatalf("expected kokoro-v1.1-zh model record preserved while catalog still lists it: %v", err)
		}
	})

	t.Run("skips cleanup when pid file is unverifiable and retries after transient removal failure", func(t *testing.T) {
		fake := newFakeTool(t)
		weightsDir, _, _, modelRecord, _, jobPID, _ := setupOrphanedFiles(t, fake.tool.BaseDirectory, fake.tool.StateDirectory)
		// Malformed PID file yields diskJobUnavailable; cleanup must skip without latching.
		if err := os.WriteFile(jobPID, []byte("not-a-pid\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		fake.write("tts-status.json", ttsInt8CatalogStatusDoc("0.1.0.dev111", "", "", "stopped", nil))

		lib := NewTts(TtsOptions{
			Tool:         &fake.tool,
			Environment:  fakeSpeechEnv(),
			JobDirectory: filepath.Join(t.TempDir(), "jobs"),
		})
		defer lib.Close()

		lib.Refresh(context.Background())
		if _, err := os.Stat(weightsDir); err != nil {
			t.Fatalf("expected weightsDir preserved when .pid is unverifiable: %v", err)
		}

		// Fix stale PID; make tts parent dir read-only (non-Windows non-root) to simulate a locked removal error.
		if err := os.WriteFile(jobPID, []byte("99999999\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && os.Geteuid() != 0 {
			ttsDir := filepath.Dir(weightsDir)
			if err := os.Chmod(ttsDir, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(ttsDir, 0o700) })

			lib.Refresh(context.Background())
			if _, err := os.Stat(weightsDir); err != nil {
				t.Fatalf("expected weightsDir to still exist after failed removal: %v", err)
			}
			if err := os.Chmod(ttsDir, 0o700); err != nil {
				t.Fatal(err)
			}
			// Must retry and clean once the directory is writable again.
			lib.Refresh(context.Background())
			if _, err := os.Lstat(weightsDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected weightsDir cleaned on retry after transient error, err=%v", err)
			}
			if _, err := os.Lstat(modelRecord); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected modelRecord cleaned on retry, err=%v", err)
			}
		}
	})

	t.Run("skips cleanup while active_model is kokoro-v1.1-zh and cleans once unloaded", func(t *testing.T) {
		fake := newFakeTool(t)
		weightsDir, _, _, modelRecord, _, _, _ := setupOrphanedFiles(t, fake.tool.BaseDirectory, fake.tool.StateDirectory)
		fake.write("tts-status.json", ttsInt8CatalogStatusDoc("0.1.0.dev111", "http://127.0.0.1:18380", filepath.Join(fake.state, "tts", "api-key"), "loaded", retiredKokoroV11ModelID))

		lib := NewTts(TtsOptions{
			Tool:         &fake.tool,
			Environment:  fakeSpeechEnv(),
			JobDirectory: filepath.Join(t.TempDir(), "jobs"),
		})
		defer lib.Close()

		lib.Refresh(context.Background())
		if _, err := os.Stat(weightsDir); err != nil {
			t.Fatalf("expected weightsDir to remain while active_model is kokoro-v1.1-zh: %v", err)
		}
		if _, err := os.Stat(modelRecord); err != nil {
			t.Fatalf("expected modelRecord to remain while active_model is kokoro-v1.1-zh: %v", err)
		}

		// Once sidecar switches to standby, subsequent Refresh cleans up cleanly.
		fake.write("tts-status.json", ttsInt8CatalogStatusDoc("0.1.0.dev111", "", "", "stopped", nil))
		lib.Refresh(context.Background())
		if _, err := os.Lstat(weightsDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected weightsDir to be cleaned after unload, err=%v", err)
		}
	})

	t.Run("skips cleanup while kokoro-v1.1-zh download job PID is alive", func(t *testing.T) {
		fake := newFakeTool(t)
		weightsDir, _, _, modelRecord, _, jobPID, _ := setupOrphanedFiles(t, fake.tool.BaseDirectory, fake.tool.StateDirectory)
		// Use current test process PID as an active live download job PID.
		if err := os.WriteFile(jobPID, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		fake.write("tts-status.json", ttsInt8CatalogStatusDoc("0.1.0.dev111", "", "", "stopped", nil))

		lib := NewTts(TtsOptions{
			Tool:         &fake.tool,
			Environment:  fakeSpeechEnv(),
			JobDirectory: filepath.Join(t.TempDir(), "jobs"),
		})
		defer lib.Close()

		lib.Refresh(context.Background())
		if _, err := os.Stat(weightsDir); err != nil {
			t.Fatalf("expected weightsDir to remain while download job is alive: %v", err)
		}
		if _, err := os.Stat(modelRecord); err != nil {
			t.Fatalf("expected modelRecord to remain while download job is alive: %v", err)
		}
	})

	t.Run("never follows symlinks outside tts directory", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink creation requires elevated privileges on Windows")
		}
		fake := newFakeTool(t)
		outside := t.TempDir()
		sentinel := filepath.Join(outside, "keep.txt")
		if err := os.WriteFile(sentinel, []byte("precious"), 0o600); err != nil {
			t.Fatal(err)
		}
		ttsDir := filepath.Join(fake.tool.BaseDirectory, "tts")
		if err := os.MkdirAll(ttsDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(ttsDir, retiredKokoroV11ModelID)); err != nil {
			t.Fatal(err)
		}
		lib := NewTts(TtsOptions{
			Tool:         &fake.tool,
			Environment:  fakeSpeechEnv(),
			JobDirectory: filepath.Join(t.TempDir(), "jobs"),
		})
		defer lib.Close()

		lib.cleanupRetiredKokoroV11(nil)
		if raw, err := os.ReadFile(sentinel); err != nil || string(raw) != "precious" {
			t.Fatalf("symlink target outside tts dir was touched: raw=%q err=%v", string(raw), err)
		}
	})
}

func TestStopAllSidecarsOnlyStopsVoiceSidecarsWithoutTouchingLLMs(t *testing.T) {
	fake := newFakeTool(t)
	speechKey := filepath.Join(fake.state, "speech", "api-key")
	ttsKey := filepath.Join(fake.state, "tts", "api-key")
	writeSidecarAPIKeyFile(t, speechKey, "speech-secret")
	writeSidecarAPIKeyFile(t, ttsKey, "tts-secret")

	var mu sync.Mutex
	stoppedPaths := []string{}
	var speechSrv, ttsSrv *httptest.Server
	speechSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/speech/shutdown" {
			mu.Lock()
			stoppedPaths = append(stoppedPaths, r.URL.Path)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"state":"stopped"}`))
			go speechSrv.Close()
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer speechSrv.Close()

	ttsSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/tts/shutdown" {
			mu.Lock()
			stoppedPaths = append(stoppedPaths, r.URL.Path)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"state":"stopped"}`))
			go ttsSrv.Close()
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer ttsSrv.Close()

	writeRuntimeIndexFile(t, fake.state, map[string]any{
		"speech": map[string]any{
			"base_url":     speechSrv.URL,
			"health_url":   speechSrv.URL + "/health",
			"status_url":   speechSrv.URL + "/v1/speech/status",
			"api_key_file": speechKey,
		},
		"tts": map[string]any{
			"base_url":     ttsSrv.URL,
			"health_url":   ttsSrv.URL + "/health",
			"status_url":   ttsSrv.URL + "/v1/tts/status",
			"api_key_file": ttsKey,
		},
	})

	lib := New(Options{
		Tool:         &fake.tool,
		Environment:  fakeSpeechEnv(),
		JobDirectory: filepath.Join(t.TempDir(), "jobs"),
	})
	defer lib.Close()

	res, err := lib.StopAll(context.Background(), StopOptions{
		Timeout:        2 * time.Second,
		SidecarsOnly:   true,
		StateDirectory: fake.state,
	})
	if err != nil {
		t.Fatalf("StopAll(SidecarsOnly) failed: %v", err)
	}
	if !res.OK || len(res.StoppedSidecars) != 2 {
		t.Fatalf("expected both voice sidecars stopped, got %+v", res)
	}
	if len(nonEmptyCalls(fake.calls())) != 0 {
		t.Fatalf("SidecarsOnly should not invoke LLM CLI unload/stack down: calls=%v", fake.calls())
	}
	if _, statErr := os.Stat(ResumeModelsFile(fake.state)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("SidecarsOnly must not write resume-models.json, err=%v", statErr)
	}
	mu.Lock()
	joined := strings.Join(stoppedPaths, ",")
	mu.Unlock()
	if !strings.Contains(joined, "/v1/speech/shutdown") || !strings.Contains(joined, "/v1/tts/shutdown") {
		t.Fatalf("expected both shutdown endpoints hit, got %q", joined)
	}
}

func TestStopAllSidecarsOnlySkipsStoppedRuntimeJSONWithoutPythonForks(t *testing.T) {
	fake := newFakeTool(t)
	writeLegacySidecarRuntimeFile(t, fake.state, sidecarKindSpeech, map[string]any{
		"running": false,
		"state":   "stopped",
	})
	writeLegacySidecarRuntimeFile(t, fake.state, sidecarKindTts, map[string]any{
		"running": false,
		"state":   "stopped",
	})

	lib := New(Options{
		Tool:         &fake.tool,
		Environment:  fakeSpeechEnv(),
		JobDirectory: filepath.Join(t.TempDir(), "jobs"),
	})
	defer lib.Close()

	res, err := lib.StopAll(context.Background(), StopOptions{
		Timeout:        2 * time.Second,
		SidecarsOnly:   true,
		StateDirectory: fake.state,
	})
	if err != nil {
		t.Fatalf("StopAll(SidecarsOnly) failed: %v", err)
	}
	if !res.OK || len(res.StoppedSidecars) != 0 {
		t.Fatalf("expected no sidecars stopped for already-stopped runtime.json, got %+v", res)
	}
	if len(nonEmptyCalls(fake.calls())) != 0 {
		t.Fatalf("expected zero Python CLI forks for already-stopped sidecars, got calls=%v", fake.calls())
	}
}
