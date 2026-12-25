package localmodels

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

func hostedInput(origin, key string) wire.ByokConfigInput {
	return wire.ByokConfigInput{Protocol: "openai-chat", BaseURL: origin, APIKey: key, Path: "/v1", Endpoint: "/chat/completions", ModelID: testModel}
}

func TestSelfHostedKitDiscoveryAndSwitch(t *testing.T) {
	raw, err := os.ReadFile("testdata/model-runtime-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("a", 43)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/runtimes", "/v1/runtimes/" + testModel:
			_, _ = fmt.Fprintf(w, `{"schema":"localmodels.runtimes/v1","audio":true,"models":[%s]}`, raw)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	state := t.TempDir()
	source := NewModelSource(ModelSourceOptions{StateDirectory: state, OneShot: true})
	defer source.Close()
	ctx := t.Context()
	input := hostedInput(server.URL, token)
	list, err := source.ListSelfHosted(ctx, input)
	if err != nil || list.Kit == nil || !*list.Kit || list.Audio == nil || !*list.Audio || len(list.Models) != 1 ||
		list.Models[0].ID != testModel || *list.Models[0].ContextWindow != 32768 || *list.Models[0].Concurrency != 2 || ReadOverlay(state) != nil {
		t.Fatalf("discovery = %+v, %v", list, err)
	}
	if _, err := source.Apply(ctx, ModelSourceApply{Mode: "byok", SelfHosted: &input}); err == nil {
		t.Fatal("accepted Kit as ordinary endpoint")
	}
	for _, audio := range []bool{false, true} {
		status, err := source.Apply(ctx, ModelSourceApply{Mode: "local", SelfHosted: &input, RemoteAudio: audio})
		if err != nil {
			t.Fatal(err)
		}
		saved := status.SelfHosted
		if saved == nil || !saved.Kit || !saved.Active || saved.Audio != audio || !saved.Endpoint.KeySaved || saved.Endpoint.BaseURL != server.URL || status.Byok.Configured || !IsRemoteKitModel(status.RuntimeModel) || ReadOverlay(state).UsesLocalKit() {
			t.Fatalf("wrong Kit status: %+v", status)
		}
		data, err := json.Marshal(status)
		if err != nil || bytes.Contains(data, []byte(token)) {
			t.Fatal("invalid public status")
		}
		input.APIKey = ""
		input.ReuseSavedKey = new(true)
	}
	if err := WriteModelSourceState(state, storedModelSourceFile{Mode: "subscription", Runtime: "claude"}); err != nil {
		t.Fatal(err)
	}
	status, err := source.Status(ctx)
	if err != nil || status.SelfHosted.Active || status.SelfHosted.Audio || !status.SelfHosted.Endpoint.KeySaved {
		t.Fatal("lost saved selection or retained active grant")
	}
	if _, err := source.ListSelfHosted(ctx, input); err != nil {
		t.Fatal(err)
	}
	input.BaseURL = "https://other.example.org"
	if _, err := source.ListSelfHosted(ctx, input); err == nil {
		t.Fatal("reused key across origins")
	}
}

func TestSelfHostedSeparateFromByok(t *testing.T) {
	state := t.TempDir()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if auth != "Bearer ordinary" && auth != "Bearer hosted" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/runtimes":
			if auth != "Bearer hosted" {
				t.Error("BYOK secret leaked to hosted discovery")
			}
			w.WriteHeader(http.StatusNotFound)
		case "/v1/models":
			_, _ = fmt.Fprintf(w, `{"data":[{"id":%q,"context_length":16384}]}`, testModel)
		case "/v1/chat/completions":
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	ctx := t.Context()
	source := NewModelSource(ModelSourceOptions{StateDirectory: state, OneShot: true})
	defer source.Close()
	byok := hostedInput(server.URL, "ordinary")
	hosted := hostedInput(server.URL, "hosted")
	if _, err := source.Apply(ctx, ModelSourceApply{Mode: "byok", Byok: &byok}); err != nil {
		t.Fatal(err)
	}
	list, err := source.ListSelfHosted(ctx, hosted)
	if err != nil || list.Kit == nil || *list.Kit || len(list.Models) != 1 {
		t.Fatalf("list: %+v, %v", list, err)
	}
	if _, err := source.Apply(ctx, ModelSourceApply{Mode: "byok", SelfHosted: &hosted}); err != nil {
		t.Fatal(err)
	}
	for _, active := range []bool{true, false} {
		if !active {
			byok.APIKey = ""
			byok.ReuseSavedKey = new(true)
			if _, err := source.Apply(ctx, ModelSourceApply{Mode: "byok", Byok: &byok}); err != nil {
				t.Fatal(err)
			}
		}
		status, err := source.Status(ctx)
		if err != nil || status.SelfHosted.Active != active || status.SelfHosted.Kit || !status.SelfHosted.Endpoint.KeySaved || !status.Byok.KeySaved {
			t.Fatalf("status: %+v, %v", status, err)
		}
		creds, err := LoadByokCredentials(state)
		if err != nil || creds == nil || creds.APIKey != map[bool]string{true: "hosted", false: "ordinary"}[active] {
			t.Fatal("wrong active credentials")
		}
	}
}

func TestSelfHostedDiscoveryRefusesAmbiguousResponses(t *testing.T) {
	source := NewModelSource(ModelSourceOptions{StateDirectory: t.TempDir(), OneShot: true})
	defer source.Close()
	for _, c := range []int{401, 403, 302, 500, 200} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/runtimes" {
				t.Error("unexpected fallback")
			}
			w.Header().Set("Location", "/v1/models")
			w.WriteHeader(c)
			_, _ = w.Write([]byte("{}"))
		}))
		input := hostedInput(server.URL, strings.Repeat("x", 43))
		_, err := source.ListSelfHosted(t.Context(), input)
		server.Close()
		var typed *ModelSourceError
		if !errors.As(err, &typed) || (c == 401 || c == 403) && typed.Code != "BYOK_AUTH_FAILED" {
			t.Fatalf("status %d: %v", c, err)
		}
	}
}
