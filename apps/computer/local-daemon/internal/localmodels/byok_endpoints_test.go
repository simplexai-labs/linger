package localmodels

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

const (
	endpointA = "aaaaaaaa"
	endpointB = "bbbbbbbb"
)

// byokServer accepts the listed keys on every chat path and reports each
// request as "<path> <key>".
func byokServer(t *testing.T, keys ...string) (origin string, requests func() []string) {
	t.Helper()
	seen := make(chan string, 64)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !slices.Contains(keys, key) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/models") {
			_, _ = fmt.Fprintf(w, `{"data":[{"id":%q,"context_length":16384}]}`, testModel)
			return
		}
		seen <- r.URL.Path + " " + key
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	t.Cleanup(server.Close)
	return server.URL, func() []string {
		var got []string
		for len(seen) > 0 {
			got = append(got, <-seen)
		}
		return got
	}
}

func newEndpointSource(t *testing.T, state string) *ModelSource {
	t.Helper()
	source := NewModelSource(ModelSourceOptions{StateDirectory: state})
	t.Cleanup(source.Close)
	return source
}

func saveEndpoint(t *testing.T, source *ModelSource, id string, input wire.ByokConfigInput) wire.ModelSourceStatus {
	t.Helper()
	status, err := source.SaveByokEndpoint(t.Context(), id, input)
	if err != nil {
		t.Fatalf("save %s: %v", id, err)
	}
	return status
}

func endpointIDs(status wire.ModelSourceStatus) (saved []string, active string) {
	for _, endpoint := range status.ByokEndpoints {
		saved = append(saved, endpoint.ID)
		if endpoint.Active {
			active += endpoint.ID
		}
	}
	return saved, active
}

func requireErrorCode(t *testing.T, err error, code string) {
	t.Helper()
	var typed *ModelSourceError
	if !errors.As(err, &typed) || typed.Code != code {
		t.Fatalf("error = %v, want code %s", err, code)
	}
}

// Endpoints that share a server and a model ID differ only in their key, which
// is the case a lookup by address or model would confuse.
func TestEachByokEndpointServesItsOwnSelector(t *testing.T) {
	origin, _ := byokServer(t, "key-default", "key-a", "key-b")
	state := t.TempDir()
	source := newEndpointSource(t, state)
	first := hostedInput(origin, "key-default")
	if _, err := source.Apply(t.Context(), ModelSourceApply{Mode: "byok", Byok: &first}); err != nil {
		t.Fatal(err)
	}
	saveEndpoint(t, source, endpointA, hostedInput(origin, "key-a"))
	status := saveEndpoint(t, source, endpointB, hostedInput(origin, "key-b"))

	if saved, active := endpointIDs(status); !slices.Equal(saved, []string{"default", endpointA, endpointB}) || active != "default" {
		t.Fatalf("saved %v with %q active, want all three with default active", saved, active)
	}
	raw, err := json.Marshal(status)
	if err != nil || strings.Contains(string(raw), "key-") {
		t.Fatalf("status exposed a key: %s, %v", raw, err)
	}
	if got := ReadOverlay(state).RuntimeModel; got != "localmodels-byok/"+testModel {
		t.Fatalf("saving an endpoint moved the source to %s", got)
	}
	for id, key := range map[string]string{"localmodels-byok": "key-default", "localmodels-byok-ep-aaaaaaaa": "key-a", "localmodels-byok-ep-bbbbbbbb": "key-b"} {
		selector := id + "/" + testModel
		if err := source.EnsureGatewayForModel(t.Context(), "pi", selector); err != nil {
			t.Fatal(err)
		}
		if got := source.ResolvePiModel(selector).PiModel; got != selector {
			t.Errorf("%s resolved to %q", selector, got)
		}
		if got := readManagedPiModels(ManagedPiDir(state))[id].APIKey; got != key {
			t.Errorf("Pi calls %s with %q, want %q", id, got, key)
		}
	}
	for _, slot := range []endpointSlot{defaultByokSlot, endpointA, endpointB} {
		info, err := os.Stat(slot.credentialsPath(state))
		// Windows reports no Unix permission bits; the file's ACL is not checked here.
		if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Errorf("credentials of %s: %v, %v, want an owner-only file", slot.byokEndpointID(), info, err)
		}
	}
}

func TestExplicitByokSelectorNeverUsesAnotherEndpoint(t *testing.T) {
	origin, _ := byokServer(t, "key-default", "key-a")
	state := t.TempDir()
	source := newEndpointSource(t, state)
	first := hostedInput(origin, "key-default")
	if _, err := source.Apply(t.Context(), ModelSourceApply{Mode: "byok", Byok: &first}); err != nil {
		t.Fatal(err)
	}
	saveEndpoint(t, source, endpointA, hostedInput(origin, "key-a"))
	for _, selector := range []string{
		"localmodels-byok-ep-" + endpointB + "/" + testModel,   // never saved
		"localmodels-byok-ep-" + endpointA + "/replaced-model", // now serves another model
		"localmodels-byok-ep-ZZ/" + testModel,                  // not an ID this Computer writes
		"localmodels-byok-ep-../" + testModel,
	} {
		if err := source.EnsureGatewayForModel(t.Context(), "pi", selector); err == nil {
			t.Errorf("%s ran on another endpoint", selector)
		}
		if got := source.ResolvePiModel(selector).PiModel; got != "" {
			t.Errorf("%s took the limits of %s", selector, got)
		}
	}
}

func TestSwitchToSavedByokEndpoint(t *testing.T) {
	origin, _ := byokServer(t, "key-default", "key-a", "key-new")
	state := t.TempDir()
	source := newEndpointSource(t, state)
	first := hostedInput(origin, "key-default")
	if _, err := source.Apply(t.Context(), ModelSourceApply{Mode: "byok", Byok: &first}); err != nil {
		t.Fatal(err)
	}
	saveEndpoint(t, source, endpointA, hostedInput(origin, "key-a"))
	selector := "localmodels-byok-ep-" + endpointA + "/" + testModel
	status, err := source.Apply(t.Context(), ModelSourceApply{Mode: "byok", ByokEndpointID: endpointA})
	if err != nil {
		t.Fatal(err)
	}
	if _, active := endpointIDs(status); status.Mode != "byok" || status.RuntimeModel != selector || active != endpointA {
		t.Fatalf("switched to %+v", status)
	}

	raw, err := os.ReadFile(filepath.Join(state, "model-source.json"))
	var disk storedModelSourceFile
	if err != nil || json.Unmarshal(raw, &disk) != nil || isSupportedModelSourceMode(disk.Mode) || disk.Mode == selfHostedSlot.diskMode() {
		t.Fatalf("an older Computer would accept mode %q and replace the source: %v", disk.Mode, err)
	}

	// A library refresh, a restart and an edit of another endpoint all keep it.
	if _, _, err := SyncLocalPiProfile(state, nil, ""); err != nil {
		t.Fatal(err)
	}
	restarted := newEndpointSource(t, state)
	restarted.ReconcileOnStartup(t.Context())
	status = saveEndpoint(t, restarted, "default", hostedInput(origin, "key-new"))
	if _, active := endpointIDs(status); active != endpointA || status.RuntimeModel != selector {
		t.Fatalf("source moved to %+v", status)
	}
	if got := readManagedPiSettings(ManagedPiDir(state)); got.DefaultProvider != piProviderOf(selector) {
		t.Fatalf("Pi default moved to %s", got.DefaultProvider)
	}

	if _, err := source.Apply(t.Context(), ModelSourceApply{Mode: "byok", ByokEndpointID: endpointB}); err == nil {
		t.Fatal("switched to an endpoint that is not saved")
	}
	_, err = source.Apply(t.Context(), ModelSourceApply{Mode: "byok", ByokEndpointID: endpointA, Byok: &first})
	requireErrorCode(t, err, "MODEL_SOURCE_INVALID")
}

func TestSavedKeyIsReusedOnlyByItsOwnEndpoint(t *testing.T) {
	origin, requests := byokServer(t, "key-default", "key-a")
	source := newEndpointSource(t, t.TempDir())
	saveEndpoint(t, source, "default", hostedInput(origin, "key-default"))
	saveEndpoint(t, source, endpointA, hostedInput(origin, "key-a"))
	requests()

	reuse := hostedInput(origin, "")
	reuse.ReuseSavedKey = new(true)
	for id, key := range map[string]string{"": "key-default", endpointA: "key-a"} {
		if _, err := source.TestByok(t.Context(), id, reuse); err != nil {
			t.Fatal(err)
		}
		if got := requests(); !slices.Equal(got, []string{"/v1/chat/completions " + key}) {
			t.Errorf("test of %q sent %v, want %s", id, got, key)
		}
		if _, err := source.ListByokModels(t.Context(), id, reuse); err != nil {
			t.Error(err)
		}
	}
	_, err := source.SaveByokEndpoint(t.Context(), endpointB, reuse)
	requireErrorCode(t, err, "BYOK_INVALID_CONFIG")
}

func TestRemoveByokEndpoint(t *testing.T) {
	origin, _ := byokServer(t, "key-default", "key-a")
	state := t.TempDir()
	source := newEndpointSource(t, state)
	saveEndpoint(t, source, "default", hostedInput(origin, "key-default"))
	saveEndpoint(t, source, endpointA, hostedInput(origin, "key-a"))
	paths := map[string]string{"codex": filepath.Join(state, "codex")}
	if _, err := source.Apply(t.Context(), ModelSourceApply{Mode: "byok", ByokEndpointID: endpointA, RuntimePaths: paths}); err != nil {
		t.Fatal(err)
	}

	for range 2 { // A repeated removal succeeds.
		status, err := source.RemoveByokEndpoint(t.Context(), endpointA)
		if err != nil {
			t.Fatal(err)
		}
		if saved, active := endpointIDs(status); !slices.Equal(saved, []string{"default"}) || active != "" || status.Mode != "subscription" {
			t.Fatalf("status after removing the active endpoint = %+v", status)
		}
	}
	if _, err := os.Stat(endpointSlot(endpointA).credentialsPath(state)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the key is still on disk: %v", err)
	}
	profile, err := os.ReadFile(filepath.Join(ManagedPiDir(state), "models.json"))
	if err != nil || strings.Contains(string(profile), "key-a") || !strings.Contains(string(profile), "key-default") {
		t.Fatalf("Pi profile keeps the wrong endpoints: %v", err)
	}
	err = source.EnsureGatewayForModel(t.Context(), "pi", "localmodels-byok-ep-"+endpointA+"/"+testModel)
	requireErrorCode(t, err, "BYOK_INVALID_CONFIG")
	if err := source.EnsureGatewayForModel(t.Context(), "pi", "localmodels-byok/"+testModel); err != nil {
		t.Fatalf("Agents on the remaining endpoint cannot run: %v", err)
	}

	if _, err := source.RemoveByokEndpoint(t.Context(), "default"); err != nil {
		t.Fatal(err)
	}
	// Without its provider, Pi has nothing to run the default endpoint's model on.
	profile, err = os.ReadFile(filepath.Join(ManagedPiDir(state), "models.json"))
	if err != nil || strings.Contains(string(profile), "key-default") {
		t.Fatalf("Pi profile keeps the removed default endpoint: %v", err)
	}
}

// A default provider in Pi's profile without saved credentials still runs.
func TestDefaultByokProviderRunsWithoutSavedCredentials(t *testing.T) {
	source := newEndpointSource(t, t.TempDir())
	if err := source.EnsureGatewayForModel(t.Context(), "pi", "localmodels-byok/hosted"); err != nil {
		t.Fatal(err)
	}
}

// Each custom path needs its own loopback proxy, so an Agent on one endpoint
// keeps its connection while another endpoint is used, edited or removed.
// callAsPi sends the request Pi would send to one provider of its profile.
func callAsPi(t *testing.T, state, providerID string) {
	t.Helper()
	entry := readManagedPiModels(ManagedPiDir(state))[providerID]
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, entry.BaseURL+"/chat/completions", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+entry.APIKey)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Errorf("%s: %v", providerID, err)
		return
	}
	_ = response.Body.Close()
}

func TestCustomPathByokEndpointsRunSideBySide(t *testing.T) {
	origin, requests := byokServer(t, "key-a", "key-b")
	state := t.TempDir()
	source := newEndpointSource(t, state)
	for id, key := range map[string]string{endpointA: "key-a", endpointB: "key-b"} {
		input := hostedInput(origin, key)
		input.Endpoint = "/custom/" + id
		saveEndpoint(t, source, id, input)
	}
	requests()
	call := func(id string) string {
		t.Helper()
		callAsPi(t, state, "localmodels-byok-ep-"+id)
		return strings.Join(requests(), ",")
	}
	for id, key := range map[string]string{endpointA: "key-a", endpointB: "key-b"} {
		if got, want := call(id), "/v1/custom/"+id+" "+key; got != want {
			t.Errorf("%s reached %q, want %q", id, got, want)
		}
	}
	if _, err := source.RemoveByokEndpoint(t.Context(), endpointA); err != nil {
		t.Fatal(err)
	}
	if got, want := call(endpointB), "/v1/custom/"+endpointB+" key-b"; got != want {
		t.Errorf("after removing the other endpoint reached %q, want %q", got, want)
	}
}

func TestUnreadableByokEndpointStaysListedAndReplaceable(t *testing.T) {
	origin, _ := byokServer(t, "key-default", "key-a")
	state := t.TempDir()
	source := newEndpointSource(t, state)
	saveEndpoint(t, source, "default", hostedInput(origin, "key-default"))
	if err := os.WriteFile(endpointSlot(endpointA).credentialsPath(state), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	status, err := source.Status(t.Context())
	if err != nil || len(status.ByokEndpoints) != 2 || !status.Byok.Configured {
		t.Fatalf("status = %+v, %v", status, err)
	}
	if got := status.ByokEndpoints[1]; got.ID != endpointA || got.Endpoint.Configured || got.RuntimeModel != "" {
		t.Fatalf("unreadable endpoint = %+v", got)
	}
	status = saveEndpoint(t, source, endpointA, hostedInput(origin, "key-a"))
	if !status.ByokEndpoints[1].Endpoint.Configured {
		t.Fatal("could not replace an unreadable endpoint")
	}
}

func TestSaveByokEndpointRefusesWhatStatusOrAgentsCannotHold(t *testing.T) {
	origin, _ := byokServer(t, "key")
	state := t.TempDir()
	source := newEndpointSource(t, state)
	for _, id := range []string{"AAAAAAAA", "../aaaaa", "self-hosted", "aaaaaaaaa"} {
		_, err := source.SaveByokEndpoint(t.Context(), id, hostedInput(origin, "key"))
		requireErrorCode(t, err, "BYOK_INVALID_CONFIG")
	}
	long := hostedInput(origin, "key")
	long.ModelID = strings.Repeat("m", provider.MaxRuntimeModelTextRunes)
	_, err := source.SaveByokEndpoint(t.Context(), endpointA, long)
	requireErrorCode(t, err, "BYOK_INVALID_CONFIG")

	for i := range maxByokEndpoints {
		creds := ByokCredentials{slot: endpointSlot(fmt.Sprintf("%08x", i)), Protocol: "openai-chat", BaseURL: origin, Path: "/v1", Endpoint: "/chat/completions", ByokModel: ByokModel{ModelID: testModel}, APIKey: "key"}
		if err := SaveByokCredentials(state, creds); err != nil {
			t.Fatal(err)
		}
	}
	_, err = source.SaveByokEndpoint(t.Context(), endpointA, hostedInput(origin, "key"))
	requireErrorCode(t, err, "BYOK_INVALID_CONFIG")
	saveEndpoint(t, source, "00000000", hostedInput(origin, "key"))
}

// TeamHub moves Agents to what a save returns, so a model the refreshed
// catalog lacks must not come back as another endpoint's model.
func TestSwitchingSourcesKeepsEveryCustomPathEndpoint(t *testing.T) {
	origin, requests := byokServer(t, "key-default", "key-a")
	state := t.TempDir()
	source := newEndpointSource(t, state)
	for id, key := range map[string]string{"default": "key-default", endpointA: "key-a"} {
		input := hostedInput(origin, key)
		input.Endpoint = "/custom/" + id
		saveEndpoint(t, source, id, input)
	}
	for _, apply := range []ModelSourceApply{
		{Mode: "subscription", Runtime: "claude"},
		{Mode: "byok", ByokEndpointID: "default"},
		{Mode: "subscription", Runtime: "claude"},
		{Mode: "byok", ByokEndpointID: endpointA},
	} {
		if _, err := source.Apply(t.Context(), apply); err != nil {
			t.Fatal(err)
		}
		requests()
		callAsPi(t, state, "localmodels-byok")
		callAsPi(t, state, "localmodels-byok-ep-"+endpointA)
		if got, want := requests(), []string{"/v1/custom/default key-default", "/v1/custom/" + endpointA + " key-a"}; !slices.Equal(got, want) {
			t.Errorf("after switching to %s %s reached %q, want %q", apply.Mode, apply.ByokEndpointID, got, want)
		}
	}
}

func TestSwitchToSavedByokEndpointNeverPicksAnotherModel(t *testing.T) {
	origin, _ := byokServer(t, "key-default", "key-a")
	selectors := map[string]string{
		"default": "localmodels-byok/" + testModel,
		endpointA: "localmodels-byok-ep-" + endpointA + "/" + testModel,
	}
	hidden := ""
	source := NewModelSource(ModelSourceOptions{StateDirectory: t.TempDir(), OnApplied: func(context.Context) map[string][]RuntimeModelOption {
		var offered []RuntimeModelOption
		for _, selector := range selectors {
			if selector != hidden {
				offered = append(offered, RuntimeModelOption{ID: selector, IsDefault: true})
			}
		}
		return map[string][]RuntimeModelOption{"pi": offered}
	}})
	defer source.Close()
	saveEndpoint(t, source, "default", hostedInput(origin, "key-default"))
	saveEndpoint(t, source, endpointA, hostedInput(origin, "key-a"))
	for id, selector := range selectors {
		hidden = selector
		_, err := source.Apply(t.Context(), ModelSourceApply{Mode: "byok", ByokEndpointID: id})
		requireErrorCode(t, err, "MODEL_SOURCE_FAILED")
	}
}

func TestSaveByokEndpointReportsWhatAgentsCanSelect(t *testing.T) {
	origin, _ := byokServer(t, "key")
	selector := "localmodels-byok-ep-" + endpointA + "/" + testModel
	offered := []RuntimeModelOption{
		{ID: "localmodels-byok/other", IsDefault: true},
		{ID: selector, AllowedReasoningEffort: []string{"low", "high"}, DefaultReasoningEffort: "low"},
	}
	source := NewModelSource(ModelSourceOptions{StateDirectory: t.TempDir(), OnApplied: func(context.Context) map[string][]RuntimeModelOption {
		return map[string][]RuntimeModelOption{"pi": offered}
	}})
	defer source.Close()
	status := saveEndpoint(t, source, endpointA, hostedInput(origin, "key"))
	if got := status.ByokEndpoints[0]; got.RuntimeModel != selector || got.ReasoningEffort != "low" {
		t.Fatalf("saved endpoint = %+v", got)
	}
	offered = offered[:1]
	_, err := source.SaveByokEndpoint(t.Context(), endpointA, hostedInput(origin, "key"))
	requireErrorCode(t, err, "MODEL_SOURCE_FAILED")
}

// byokModelServer lists every model in windows with its context window, and
// refuses the ones in broken. It reports which models were asked for a reply.
type byokModelServer struct {
	origin  string
	mu      sync.Mutex
	windows map[string]int
	broken  string
	asked   []string
	active  int
	most    int
}

func newByokModelServer(t *testing.T, windows map[string]int) *byokModelServer {
	t.Helper()
	s := &byokModelServer{windows: windows}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			s.mu.Lock()
			defer s.mu.Unlock()
			rows := []map[string]any{}
			for id, window := range s.windows {
				rows = append(rows, map[string]any{"id": id, "context_length": window})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": rows})
			return
		}
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.mu.Lock()
		if !slices.Contains(s.asked, body.Model) {
			s.asked = append(s.asked, body.Model)
		}
		s.active++
		s.most = max(s.most, s.active)
		refused := s.broken == body.Model
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			s.active--
			s.mu.Unlock()
		}()
		if refused {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		time.Sleep(5 * time.Millisecond)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	t.Cleanup(server.Close)
	s.origin = server.URL
	return s
}

func (s *byokModelServer) set(windows map[string]int, broken string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.windows, s.broken = windows, broken
}

// takeAsked returns the models asked since the last call, sorted.
func (s *byokModelServer) takeAsked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	asked := slices.Sorted(slices.Values(s.asked))
	s.asked = nil
	return asked
}

func (s *byokModelServer) input(key string, models ...string) wire.ByokConfigInput {
	input := hostedInput(s.origin, key)
	input.ModelID, input.OtherModelIDs = models[0], models[1:]
	return input
}

func piModelWindows(t *testing.T, state, providerID string) (ids []string, windows []uint64) {
	t.Helper()
	for _, model := range readManagedPiModels(ManagedPiDir(state))[providerID].Models {
		ids = append(ids, model.ID)
		windows = append(windows, model.ContextWindow)
	}
	return ids, windows
}

func TestOneByokEndpointServesEveryEnabledModel(t *testing.T) {
	server := newByokModelServer(t, map[string]int{"vendor/gpt": 400000, "vendor/deepseek": 64000, "vendor/unused": 8192})
	state := t.TempDir()
	source := newEndpointSource(t, state)
	saveEndpoint(t, source, endpointB, server.input("other-key", "vendor/unused"))
	status := saveEndpoint(t, source, endpointA, server.input("key", "vendor/gpt", "vendor/deepseek", "vendor/gpt", "vendor/deepseek"))

	providerID := "localmodels-byok-ep-" + endpointA
	saved := status.ByokEndpoints[0]
	if saved.RuntimeModel != providerID+"/vendor/gpt" || !slices.Equal(saved.OtherModelIDs, []string{"vendor/deepseek"}) {
		t.Fatalf("saved endpoint = %+v, want each model once with the first as default", saved)
	}
	restarted := newEndpointSource(t, state)
	restarted.ReconcileOnStartup(t.Context())
	ids, windows := piModelWindows(t, state, providerID)
	if !slices.Equal(ids, []string{"vendor/gpt", "vendor/deepseek"}) || !slices.Equal(windows, []uint64{400000, 64000}) {
		t.Fatalf("Pi lists %v with windows %v", ids, windows)
	}
	for model, window := range map[string]uint64{"vendor/gpt": 400000, "vendor/deepseek": 64000} {
		selector := providerID + "/" + model
		if err := restarted.EnsureGatewayForModel(t.Context(), "pi", selector); err != nil {
			t.Errorf("%s cannot run: %v", selector, err)
		}
		if got := restarted.ResolvePiModel(selector); got.PiModel != selector || got.ContextWindow != window {
			t.Errorf("%s resolved to %q with window %d, want %d", selector, got.PiModel, got.ContextWindow, window)
		}
	}
	// Enabled on the other endpoint only, so this one's key must not pay for it.
	err := restarted.EnsureGatewayForModel(t.Context(), "pi", providerID+"/vendor/unused")
	requireErrorCode(t, err, "BYOK_INVALID_CONFIG")

	saveEndpoint(t, restarted, endpointA, server.input("key", "vendor/deepseek"))
	if ids, _ := piModelWindows(t, state, providerID); !slices.Equal(ids, []string{"vendor/deepseek"}) {
		t.Fatalf("Pi still lists %v", ids)
	}
	err = restarted.EnsureGatewayForModel(t.Context(), "pi", providerID+"/vendor/gpt")
	requireErrorCode(t, err, "BYOK_INVALID_CONFIG")
}

func TestSaveByokEndpointChecksTheDefaultAndNewModels(t *testing.T) {
	windows := map[string]int{"one": 8192, "two": 16384, "three": 32768}
	server := newByokModelServer(t, windows)
	state := t.TempDir()
	source := newEndpointSource(t, state)
	expect := func(step string, want ...string) {
		t.Helper()
		if got := server.takeAsked(); !slices.Equal(got, want) {
			t.Fatalf("%s asked %v, want %v", step, got, want)
		}
	}
	saveEndpoint(t, source, endpointA, server.input("key", "one", "two"))
	expect("first save", "one", "two")

	// A saved model that is down must not block adding another one.
	server.set(windows, "two")
	saveEndpoint(t, source, endpointA, server.input("key", "one", "two", "three"))
	expect("adding a model", "one", "three")

	before, err := os.ReadFile(endpointSlot(endpointA).credentialsPath(state))
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []wire.ByokConfigInput{
		server.input("new-key", "one", "two", "three"),
		server.input("key", "two", "one"),
	} {
		_, err := source.SaveByokEndpoint(t.Context(), endpointA, input)
		if err == nil || !strings.HasPrefix(err.Error(), "two: ") {
			t.Fatalf("error = %v, want one naming the model that failed", err)
		}
	}
	if _, err := source.TestByok(t.Context(), endpointA, server.input("key", "one", "two")); err == nil {
		t.Fatal("a test passed with a model that does not work")
	}
	after, err := os.ReadFile(endpointSlot(endpointA).credentialsPath(state))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("a refused save changed the saved endpoint: %v", err)
	}
}

func TestByokModelLimits(t *testing.T) {
	windows := map[string]int{}
	var models []string
	for i := range maxByokModels {
		models = append(models, fmt.Sprintf("model-%02d", i))
		windows[models[i]] = 8192
	}
	server := newByokModelServer(t, windows)
	source := newEndpointSource(t, t.TempDir())
	saveEndpoint(t, source, endpointA, server.input("key", models[1:]...))
	if server.most > maxByokModelChecks {
		t.Fatalf("checked %d models at a time, want at most %d", server.most, maxByokModelChecks)
	}
	saveEndpoint(t, source, "default", server.input("key", models[0]))

	_, err := source.SaveByokEndpoint(t.Context(), endpointB, server.input("key", models[0]))
	requireErrorCode(t, err, "BYOK_INVALID_CONFIG")
	// Saving an endpoint again replaces its own models instead of adding them.
	saveEndpoint(t, source, endpointA, server.input("key", models[1:]...))
}

func TestAutomaticByokWindowRefreshCoversEveryModel(t *testing.T) {
	server := newByokModelServer(t, map[string]int{"one": 8192, "two": 16384})
	state := t.TempDir()
	source := newEndpointSource(t, state)
	input := server.input("key", "one", "two")
	input.ContextWindow = new(uint64(4096))
	if _, err := source.Apply(t.Context(), ModelSourceApply{Mode: "byok", Byok: &input}); err != nil {
		t.Fatal(err)
	}
	server.set(map[string]int{"one": 65536, "two": 32768}, "")
	source.RefreshAutomaticByokWindow(t.Context())
	if _, windows := piModelWindows(t, state, byokPiProviderID); !slices.Equal(windows, []uint64{4096, 32768}) {
		t.Fatalf("windows = %v, want the pinned one kept and the automatic one refreshed", windows)
	}
}
