package localmodels

import (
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
	"testing"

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
		entry := readManagedPiModels(ManagedPiDir(state))["localmodels-byok-ep-"+id]
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, entry.BaseURL+"/chat/completions", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+entry.APIKey)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return err.Error()
		}
		_ = response.Body.Close()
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
		creds := ByokCredentials{slot: endpointSlot(fmt.Sprintf("%08x", i)), Protocol: "openai-chat", BaseURL: origin, Path: "/v1", Endpoint: "/chat/completions", ModelID: testModel, APIKey: "key"}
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
