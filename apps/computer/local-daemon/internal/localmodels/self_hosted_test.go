package localmodels

import (
	"context"
	"path/filepath"
	"time"

	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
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
	failing := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if failing {
			w.WriteHeader(http.StatusInternalServerError)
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
	lib := New(Options{StateDirectory: state})
	defer lib.Close()
	source := NewModelSource(ModelSourceOptions{StateDirectory: state, Library: lib, OnApplied: func(context.Context) map[string][]RuntimeModelOption {
		sel := ReadOverlay(state).RuntimeModel
		if IsRemoteKitModel(sel) {
			b := lib.ResolvePiModel(sel)
			if b.ContextWindow != 32768 || b.Concurrency != 2 {
				t.Errorf("missing initial Kit limits: %d/%d", b.ContextWindow, b.Concurrency)
			}
		}
		return nil
	}})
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
	wrong := hostedInput(server.URL, strings.Repeat("z", 43))
	_, err = source.Apply(ctx, ModelSourceApply{Mode: "local", SelfHosted: &wrong})
	var refusal *ModelSourceError
	if !errors.As(err, &refusal) || refusal.Code != "BYOK_AUTH_FAILED" {
		t.Fatalf("wrong save error: %v", err)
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
		if (lib.RemoteAudioSelector() != "") != audio {
			t.Fatal("audio destination did not follow the grant")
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
	failing = true
	if _, err := source.ListSelfHosted(ctx, input); err == nil {
		t.Fatal("offered a failing Kit as an ordinary server")
	}
	if _, err := source.Apply(ctx, ModelSourceApply{Mode: "byok", SelfHosted: &input}); err == nil {
		t.Fatal("saved a failing Kit as an ordinary server")
	}
	failing = false
	selector := ReadOverlay(state).LastKit
	if lib.RemoteAudioSelector() != "" {
		t.Fatal("retained remote audio after switching away")
	}
	input.BaseURL = "https://other.example.org"
	if _, err := source.ListSelfHosted(ctx, input); err == nil {
		t.Fatal("reused key across origins")
	}
	status, err = source.Apply(ctx, ModelSourceApply{Mode: "byok", ForgetSelfHosted: true})
	if err != nil || status.Mode != "subscription" || status.SelfHosted.Endpoint.Configured || lib.remoteFor(selector) != nil {
		t.Fatal("Kit still saved after removal")
	}
	if _, err := readRemoteConnection(state, selector); err == nil {
		t.Fatal("Kit key recovered from disk after removal")
	}
	input = hostedInput(server.URL, token)
	if _, err := source.Apply(ctx, ModelSourceApply{Mode: "local", SelfHosted: &input, RemoteAudio: true}); err != nil {
		t.Fatal(err)
	}
	status, err = source.Apply(ctx, ModelSourceApply{Mode: "byok", ForgetSelfHosted: true})
	if err != nil || status.SelfHosted.Active || status.SelfHosted.Endpoint.KeySaved || lib.RemoteAudioSelector() != "" {
		t.Fatal("active Kit was not disconnected")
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
	result, err := source.Apply(ctx, ModelSourceApply{Mode: "byok", SelfHosted: &hosted})
	if err != nil {
		t.Fatal(err)
	}
	selector := result.RuntimeModel
	private, _, _ := strings.Cut(selector, "/")
	if !isHostedPiModel(selector) || !IsByokRuntimeModel(selector) || result.Mode != "byok" {
		t.Fatal("expected an independent provider on the existing wire mode")
	}
	raw, err := os.ReadFile(filepath.Join(state, "model-source.json"))
	var disk storedModelSourceFile
	if err != nil || json.Unmarshal(raw, &disk) != nil || disk.Mode != "self_hosted" || isSupportedModelSourceMode(disk.Mode) {
		t.Fatal("old Computers could reconcile this source as cloud BYOK")
	}
	if _, _, err := SyncLocalPiProfile(state, nil, ""); err != nil {
		t.Fatal(err)
	}
	if got := readManagedPiSettings(ManagedPiDir(state)); got.DefaultProvider != private {
		t.Fatal("library sync lost private default")
	}
	resident := NewModelSource(ModelSourceOptions{StateDirectory: state})
	defer resident.Close()
	resident.ReconcileOnStartup(ctx)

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
		for _, id := range []string{selector, byokPiProviderID + "/" + testModel} {
			if err := resident.EnsureGatewayForModel(ctx, "pi", id); err != nil {
				t.Fatal(err)
			}
			if got := resident.ResolvePiModel(id).PiModel; got != id {
				t.Fatalf("binding for %s changed to %s", id, got)
			}
		}
		doc := readManagedPiModels(ManagedPiDir(state))
		if doc[private].APIKey != "hosted" || doc[byokPiProviderID].APIKey != "ordinary" {
			t.Fatal("Pi confused the two accounts")
		}
		if err := resident.EnsureGatewayForModel(ctx, "pi", private+"/replaced"); err == nil {
			t.Fatal("routed a stale private model")
		}
		creds, err := LoadByokCredentials(state)
		if err != nil || creds == nil || creds.APIKey != "ordinary" {
			t.Fatal("wrong active credentials")
		}
	}
	for _, catalog := range [][]RuntimeModelOption{{}, {{ID: byokPiProviderID + "/cloud", IsDefault: true}}} {
		if id, _ := agentRuntimeModel("byok", "pi", selector, catalog, false); id != "" {
			t.Fatal("stale catalog selected a different model")
		}
	}
	if _, err := source.Apply(ctx, ModelSourceApply{Mode: "byok", ForgetSelfHosted: true}); err != nil {
		t.Fatal(err)
	}
	if err := resident.EnsureGatewayForModel(ctx, "pi", selector); err == nil {
		t.Fatal("forgotten endpoint resumed")
	}
	if _, ok := readManagedPiModels(ManagedPiDir(state))[private]; ok {
		t.Fatal("private key remains in Pi")
	}
	if creds, _ := LoadByokCredentials(state); creds == nil || creds.APIKey != "ordinary" {
		t.Fatal("lost BYOK")
	}
}

// A save writes the credentials before the source. A stop between the two
// must not leave the Computer default refusing every message.
func TestSelfHostedInterruptedSaveRecovers(t *testing.T) {
	state := t.TempDir()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer server.Close()
	source := NewModelSource(ModelSourceOptions{StateDirectory: state, OneShot: true})
	defer source.Close()
	input := hostedInput(server.URL, "key")
	saved, err := source.Apply(t.Context(), ModelSourceApply{Mode: "byok", SelfHosted: &input})
	if err != nil {
		t.Fatal(err)
	}
	creds, err := loadEndpointCredentials(state, selfHostedSlot)
	if err != nil || creds == nil {
		t.Fatalf("saved credentials: %v", err)
	}
	next := *creds
	next.BaseURL = "http://127.0.0.1:1"
	if err := SaveByokCredentials(state, next); err != nil {
		t.Fatal(err)
	}

	resident := NewModelSource(ModelSourceOptions{StateDirectory: state})
	defer resident.Close()
	for _, model := range []string{"", next.selector()} {
		if err := resident.EnsureGatewayForModel(t.Context(), "pi", model); err != nil {
			t.Fatalf("model %q: %v", model, err)
		}
	}
	if got := ReadOverlay(state); !got.usesEndpoint(selfHostedSlot) || got.RuntimeModel != next.selector() {
		t.Fatalf("source did not follow the saved credentials: %+v", got)
	}
	if err := resident.EnsureGatewayForModel(t.Context(), "pi", saved.RuntimeModel); err == nil {
		t.Fatal("sent the replaced server's Agent to the new server")
	}
}

func TestSelfHostedDiscoveryBehindProxy(t *testing.T) {
	for _, c := range []struct {
		name                 string
		kit, proxied, direct bool
		code                 string
	}{
		{"ordinary server", false, true, false, ""},
		{"Kit", true, true, true, ""},
		{"Kit the proxy cannot reach", true, false, true, ""},
		{"Kit only the proxy can reach", true, true, false, "BYOK_UNREACHABLE"},
	} {
		t.Run(c.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/v1/runtimes" && c.kit:
					_, _ = w.Write([]byte(`{"schema":"localmodels.runtimes/v1","models":[]}`))
				case r.URL.Path == "/v1/models":
					_, _ = w.Write([]byte(`{"data":[{"id":"served"}]}`))
				case r.URL.Path == "/v1/chat/completions":
					_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			upstream := server.Listener.Addr().String()
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodConnect || !c.proxied {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				out, err := net.Dial("tcp", upstream)
				if err != nil {
					t.Error(err)
					return
				}
				defer out.Close()
				w.WriteHeader(http.StatusOK)
				in, buffered, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				defer in.Close()
				go func() { _, _ = io.Copy(out, buffered) }()
				_, _ = io.Copy(in, out)
			}))
			defer proxy.Close()

			// The test certificate names example.com; no request leaves this host.
			original := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = original })
			transport := original.(*http.Transport).Clone()
			proxyURL, _ := url.Parse(proxy.URL)
			transport.Proxy = http.ProxyURL(proxyURL)
			transport.TLSClientConfig = &tls.Config{RootCAs: x509.NewCertPool()}
			transport.TLSClientConfig.RootCAs.AddCert(server.Certificate())
			transport.DialTLSContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
				if !c.direct {
					return nil, errors.New("unreachable without the proxy")
				}
				return (&tls.Dialer{Config: &tls.Config{RootCAs: transport.TLSClientConfig.RootCAs, ServerName: "example.com"}}).DialContext(ctx, "tcp", upstream)
			}
			http.DefaultTransport = transport

			source := NewModelSource(ModelSourceOptions{StateDirectory: t.TempDir(), OneShot: true})
			defer source.Close()
			input := hostedInput("https://example.com", strings.Repeat("x", 43))
			list, err := source.ListSelfHosted(t.Context(), input)
			var refusal *ModelSourceError
			if c.code != "" {
				if !errors.As(err, &refusal) || refusal.Code != c.code || !strings.Contains(refusal.Message, "proxy") {
					t.Fatalf("got %v, want code %q naming the proxy", err, c.code)
				}
				return
			}
			if err != nil || list.Kit == nil || *list.Kit != c.kit {
				t.Fatalf("list: %+v, %v", list, err)
			}
			if !c.kit {
				if _, err := source.Apply(t.Context(), ModelSourceApply{Mode: "byok", SelfHosted: &input}); err != nil {
					t.Fatalf("save: %v", err)
				}
			}
		})
	}
}

func TestSelfHostedDiscoveryRefusesInvalidKit(t *testing.T) {
	source := NewModelSource(ModelSourceOptions{StateDirectory: t.TempDir(), OneShot: true})
	defer source.Close()
	for _, body := range []string{`{"schema":"localmodels.runtimes/v1"}`, `{"schema":"localmodels.runtimes/v2","models":{}}`} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/runtimes" {
				t.Error("treated a Kit as an ordinary server")
			}
			_, _ = w.Write([]byte(body))
		}))
		_, err := source.ListSelfHosted(t.Context(), hostedInput(server.URL, strings.Repeat("x", 43)))
		server.Close()
		var typed *ModelSourceError
		if !errors.As(err, &typed) || typed.Code != "BYOK_UPSTREAM_REJECTED" {
			t.Fatalf("%s: %v", body, err)
		}
	}
}

// Servers answer a route they do not have in many ways. The model list, not
// the Kit route, decides whether the address and the key work.
func TestSelfHostedDiscoveryAcceptsAnyUnknownRouteReply(t *testing.T) {
	for _, c := range []struct {
		name   string
		status int
		body   string
	}{
		{"JSON 200", 200, `{"error":"unknown route"}`},
		{"JSON list", 200, `[]`},
		{"web page", 200, `<!doctype html><title>Models</title>`},
		{"redirect", 302, ``},
		{"bad request", 400, `{"error":"unknown route"}`},
		{"unauthorized", 401, `{"error":"no access to this route"}`},
		{"forbidden", 403, `{"error":"forbidden"}`},
		{"not found", 404, `{"detail":"Not Found"}`},
		{"server error", 500, `Internal Server Error`},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/v1/runtimes":
					w.Header().Set("Location", "/login")
					w.WriteHeader(c.status)
					_, _ = w.Write([]byte(c.body))
				case r.Header.Get("Authorization") != "Bearer key":
					w.WriteHeader(http.StatusUnauthorized)
				case r.URL.Path == "/v1/models":
					_, _ = w.Write([]byte(`{"data":[{"id":"served"}]}`))
				case r.URL.Path == "/v1/chat/completions":
					_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
				}
			}))
			defer srv.Close()
			source := NewModelSource(ModelSourceOptions{StateDirectory: t.TempDir(), OneShot: true})
			defer source.Close()
			input := hostedInput(srv.URL, "key")
			list, err := source.ListSelfHosted(t.Context(), input)
			if err != nil || list.Kit == nil || *list.Kit || len(list.Models) != 1 {
				t.Fatalf("list: %+v, %v", list, err)
			}
			if _, err := source.Apply(t.Context(), ModelSourceApply{Mode: "byok", SelfHosted: &input}); err != nil {
				t.Fatalf("save: %v", err)
			}
			_, err = source.ListSelfHosted(t.Context(), hostedInput(srv.URL, "wrong"))
			var refusal *ModelSourceError
			if !errors.As(err, &refusal) || refusal.Code != "BYOK_AUTH_FAILED" {
				t.Fatalf("wrong key: %v", err)
			}
		})
	}
}

func TestSelfHostedDiscoveryRefusesPublicHTTP(t *testing.T) {
	source := NewModelSource(ModelSourceOptions{StateDirectory: t.TempDir()})
	defer source.Close()
	if _, err := source.ListSelfHosted(t.Context(), hostedInput("http://public.example.org:1234", "key")); err == nil {
		t.Fatal("accepted public HTTP")
	}
}

func TestSelfHostedProbeDoesNotBlockAdmission(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	source := NewModelSource(ModelSourceOptions{StateDirectory: t.TempDir()})
	defer source.Close()
	defer close(release)
	input := hostedInput(srv.URL, "key")
	done := make(chan error, 1)
	go func() {
		_, err := source.Apply(t.Context(), ModelSourceApply{Mode: "byok", SelfHosted: &input})
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("skipped probe: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("probe never started")
	}
	if !source.mu.TryLock() {
		t.Fatal("discovery blocked Run admission")
	}
	source.mu.Unlock()
}

func TestSelfHostedPrivateHTTP(t *testing.T) {
	for _, kit := range []bool{false, true} {
		requests := 0
		client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			requests++
			body := `{"error":"unsupported route"}`
			switch req.URL.Path {
			case "/v1/runtimes":
				if req.Header.Get("Authorization") != "" {
					t.Error("runtime probe exposed a key on LAN HTTP")
				}
				if kit {
					body = `{"schema":"localmodels.runtimes/v1","models":[]}`
				}
			case "/v1/models":
				if kit || req.Header.Get("Authorization") != "Bearer private-key" {
					t.Error("wrong fallback or bearer")
				}
				body = `{"data":[{"id":"local"}]}`
			default:
				t.Fatal("unexpected URL")
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
		})}
		source := NewModelSource(ModelSourceOptions{StateDirectory: t.TempDir(), HTTPClient: client})
		list, err := source.ListSelfHosted(t.Context(), hostedInput("http://192.168.1.17:1234", "private-key"))
		source.Close()
		if kit && (err == nil || requests != 1) || !kit && (err != nil || requests != 2 || len(list.Models) != 1) {
			t.Fatalf("kit=%t requests=%d err=%v", kit, requests, err)
		}
	}
}

// Many servers answer 401 to every request without their key. Only Kit's own
// refusal may keep the key from being sent over LAN HTTP.
// A proxy's own reply says nothing about the server behind it, which may be a Kit.
func TestSelfHostedPrivateHTTPKeepsKeyFromProxies(t *testing.T) {
	for _, status := range []int{301, 302, 307, 308, 502, 503, 504} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.Header.Get("Authorization") != "" {
					t.Errorf("sent the key to %s", req.URL)
				}
				header := http.Header{"Location": {"https://192.168.1.17" + req.URL.Path}}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("<html></html>")), Header: header, Request: req}, nil
			})}
			source := NewModelSource(ModelSourceOptions{StateDirectory: t.TempDir(), HTTPClient: client})
			defer source.Close()
			input := hostedInput("http://192.168.1.17", strings.Repeat("k", 40))
			_, listErr := source.ListSelfHosted(t.Context(), input)
			_, saveErr := source.Apply(t.Context(), ModelSourceApply{Mode: "byok", SelfHosted: &input})
			for step, err := range map[string]error{"list": listErr, "save": saveErr} {
				var refusal *ModelSourceError
				if !errors.As(err, &refusal) || refusal.Code != "BYOK_UPSTREAM_REJECTED" || !strings.Contains(refusal.Message, "HTTPS") {
					t.Errorf("%s: %v", step, err)
				}
			}
		})
	}
}

func TestSelfHostedPrivateHTTPRequiresKey(t *testing.T) {
	const vllm = `{"error":"Unauthorized"}`
	for _, c := range []struct{ name, refusal, key, code string }{
		{"vllm", vllm, "private-key", ""},
		{"llama-server", `{"error":{"code":401,"message":"Invalid API Key","type":"authentication_error"}}`, "private-key", ""},
		{"wrong key", vllm, "other-key", "BYOK_AUTH_FAILED"},
		{"no key", vllm, "", "BYOK_AUTH_FAILED"},
		{"gateway", `{"error":"unauthorized"}`, "private-key", ""},
		{"gateway wrong key", `{"error":"unauthorized"}`, "other-key", "BYOK_AUTH_FAILED"},
		{"kit", `{"error":"unauthorized"}`, "private-key", "BYOK_UPSTREAM_REJECTED"},
	} {
		t.Run(c.name, func(t *testing.T) {
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				auth := req.Header.Get("Authorization")
				if c.name == "kit" && auth != "" {
					t.Error("sent a Kit key over LAN HTTP")
				}
				status, body := http.StatusUnauthorized, c.refusal
				if c.name == "kit" && strings.HasPrefix(req.URL.Path, "/v1/library/") {
					status, body = http.StatusNotFound, `{"error":"not_found"}`
				}
				if auth == "Bearer private-key" {
					switch req.URL.Path {
					case "/v1/models":
						status, body = http.StatusOK, `{"data":[{"id":"local"}]}`
					case "/v1/chat/completions":
						status, body = http.StatusOK, `{"choices":[{"message":{"content":"ok"}}]}`
					default:
						status, body = http.StatusNotFound, `{"detail":"Not Found"}`
					}
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
			})}
			source := NewModelSource(ModelSourceOptions{StateDirectory: t.TempDir(), HTTPClient: client})
			defer source.Close()
			input := hostedInput("http://192.168.1.17:8000", c.key)
			list, listErr := source.ListSelfHosted(t.Context(), input)
			_, saveErr := source.Apply(t.Context(), ModelSourceApply{Mode: "byok", SelfHosted: &input})
			for step, err := range map[string]error{"list": listErr, "save": saveErr} {
				var refusal *ModelSourceError
				if c.code == "" && err != nil || c.code != "" && (!errors.As(err, &refusal) || refusal.Code != c.code) {
					t.Errorf("%s: %v, want code %q", step, err, c.code)
				}
			}
			if c.code == "" && (list.Kit == nil || *list.Kit || len(list.Models) != 1) {
				t.Errorf("wrong model list: %+v", list)
			}
		})
	}
}
