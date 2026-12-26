package localmodels

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

func TestSlotPiModelIDPrefixAndLengthBounds(t *testing.T) {
	short := SlotPiModelID("qwen4-35b-a3b")
	if short != "localmodels-lib-slot-qwen4-35b-a3b/qwen4-35b-a3b" {
		t.Fatalf("SlotPiModelID(short) = %q", short)
	}
	if !strings.HasPrefix(short, localPiProviderPrefix) || !IsSlotPiModel(short) || !IsLocalRuntimeModel(short) {
		t.Fatalf("slot Pi ID %q must satisfy local prefix checks", short)
	}
	longSlot := strings.Repeat("a", 120)
	longID := SlotPiModelID(longSlot)
	if len(longID) > 120 {
		t.Fatalf("SlotPiModelID(long) length = %d, want <= 120 (%q)", len(longID), longID)
	}
	if !IsSlotPiModel(longID) || longID != SlotPiModelID(longSlot) {
		t.Fatalf("SlotPiModelID(long) must be deterministic and slot-prefixed: %q", longID)
	}
	if invalid := SlotPiModelID("Bad Slot!"); invalid != "" {
		t.Fatalf("invalid slot_id should return empty string, got %q", invalid)
	}
}

func TestMapStatusParsesAndSanitizesSlotVariantMetadata(t *testing.T) {
	legacy := model("qwen4-35b-a3b:q4_k_m", "loaded")
	legacy["slot_id"] = "qwen4-35b-a3b"
	legacy["display_name"] = "Qwen4 35B-A3B"
	legacy["catalog_status"] = "deprecated"
	legacy["download_paused"] = false
	legacy["resumable_bytes"] = 0
	legacy["variant_update"] = map[string]any{
		"available":               true,
		"policy":                  "optional",
		"reason_code":             "recommended_variant_changed",
		"target_model_id":         "qwen4-35b-a3b:gsq-iq3s",
		"benefit_codes":           []any{"smaller_footprint", "faster_speed", "future_unknown_benefit"},
		"download_bytes":          14_000_000_000,
		"reused_bytes":            1_200_000_000,
		"coexist_disk_need_bytes": 15_000_000_000,
		"replace_disk_need_bytes": 15_000_000_000,
		"reclaimable_old_bytes":   20_000_000_000,
		"disk_free_bytes":         30_000_000_000,
		"disk_fits_coexist":       true,
		"disk_fits_replace":       true,
		"resumable_bytes":         0,
		"paused":                  false,
		"staged_ready":            false,
		"blocked_reason":          "future_unknown_block",
	}

	recommended := model("qwen4-35b-a3b:gsq-iq3s", "absent")
	recommended["slot_id"] = "qwen4-35b-a3b"
	recommended["display_name"] = "Qwen4 35B-A3B"
	recommended["catalog_status"] = "active"
	recommended["variant_update"] = map[string]any{"available": true, "policy": "optional"} // absent rows drop variant_update

	doc := status(legacy, recommended)
	doc["slots"] = []any{
		map[string]any{
			"slot_id":                "qwen4-35b-a3b",
			"display_name":           "Qwen4 35B-A3B",
			"recommended_variant_id": "qwen4-35b-a3b:gsq-iq3s",
			"active_variant_id":      "qwen4-35b-a3b:q4_k_m",
			"installed_variant_ids":  []any{"qwen4-35b-a3b:q4_k_m"},
			"state":                  "loaded",
		},
	}

	encoded, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := mapStatus(encoded, time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("mapStatus error = %v", err)
	}
	gotLegacy := modelState(snap, "qwen4-35b-a3b:q4_k_m")
	if gotLegacy == nil || gotLegacy.SlotID != "qwen4-35b-a3b" || gotLegacy.CatalogStatus != "deprecated" {
		t.Fatalf("legacy row = %+v", gotLegacy)
	}
	if gotLegacy.VariantUpdate == nil || !gotLegacy.VariantUpdate.Available || gotLegacy.VariantUpdate.Policy != "optional" {
		t.Fatalf("variant_update = %+v", gotLegacy.VariantUpdate)
	}
	if len(gotLegacy.VariantUpdate.BenefitCodes) != 2 || gotLegacy.VariantUpdate.BlockedReason != "" {
		t.Fatalf("unknown future enums must be dropped leniently, got %+v", gotLegacy.VariantUpdate)
	}
	gotRec := modelState(snap, "qwen4-35b-a3b:gsq-iq3s")
	if gotRec == nil || gotRec.VariantUpdate != nil {
		t.Fatalf("absent model must not keep variant_update: %+v", gotRec)
	}
	if len(snap.Slots) != 1 || snap.Slots[0].SlotID != "qwen4-35b-a3b" || snap.Slots[0].ActiveVariantID != "qwen4-35b-a3b:q4_k_m" {
		t.Fatalf("slots = %+v", snap.Slots)
	}
}

func TestSlotIdentityCollapsesPiCatalogAndResolvesLegacyAliases(t *testing.T) {
	fake := newFakeTool(t)
	oldID := "qwen4-35b-a3b:q4_k_m"
	newID := "qwen4-35b-a3b:gsq-iq3s"
	oldPi := "localmodels-lib-qwen4-35b-a3b-q4-k-m/Qwen4-35B-Q4_K_M"
	newPi := "localmodels-lib-qwen4-35b-a3b-gsq-iq3s/Qwen4-35B-GSQ-IQ3S"
	slotPi := SlotPiModelID("qwen4-35b-a3b")

	// Start with old variant installed + loaded.
	oldRow := model(oldID, "loaded")
	oldRow["pi_model"] = oldPi
	oldRow["slot_id"] = "qwen4-35b-a3b"
	oldRow["display_name"] = "Qwen4 35B-A3B"
	oldRow["engine"] = "polystrata"
	oldRow["context_tokens"] = 65536
	fake.write("status.json", status(oldRow))

	runtimeChangedCh := make(chan struct{}, 8)
	lib := New(Options{
		Tool:             &fake.tool,
		Environment:      map[string]string{"LOCALMODELS_FAKE_TOOL": "1"},
		JobDirectory:     filepath.Join(t.TempDir(), "jobs"),
		Publish:          func(wire.LocalModelsSnapshot) {},
		RuntimeChanged:   func() { runtimeChangedCh <- struct{}{} },
		ProgressInterval: 10 * time.Millisecond,
	})
	t.Cleanup(lib.Close)

	// Before runner.welcome negotiates local_models_variant_upgrade, slot identity MUST default to false.
	if lib.SlotIdentityEnabled() {
		t.Fatal("expected SlotIdentityEnabled() to default to false before runner.welcome")
	}
	snap := lib.Refresh(context.Background())
	gotOld := modelState(snap, oldID)
	if gotOld == nil || gotOld.SlotPiModel != slotPi {
		t.Fatalf("expected internal Refresh slot_pi_model=%q, got %+v", slotPi, gotOld)
	}
	// Snapshot() strips slot identity while disabled, so initial runner.hello PiCatalog.Merge keeps physical oldPi.
	catalog := NewPiCatalog(t.TempDir())
	piDiag := []provider.RuntimeDiagnostic{{
		Type:   "pi",
		Status: "ready",
		Models: []provider.RuntimeModel{{
			ID:                     oldPi,
			Label:                  "Qwen4 35B Q4_K_M",
			AllowedReasoningEffort: []string{"low", "high"},
			ContextWindow:          65536,
			IsDefault:              true,
		}},
	}}
	initialSnap := lib.Snapshot()
	if initialSnap == nil || initialSnap.Models[0].SlotPiModel != "" || len(initialSnap.Models[0].LegacyPiModels) != 0 {
		t.Fatalf("expected stripped slot identity before welcome, got %+v", initialSnap)
	}
	initialMerged := catalog.Merge(piDiag, nil, PiCapabilities{}, initialSnap)
	if len(initialMerged[0].Models) != 1 || initialMerged[0].Models[0].ID != oldPi || IsSlotPiModel(initialMerged[0].Models[0].ID) {
		t.Fatalf("initial Pi catalog before welcome leaked slot selector: %+v", initialMerged[0].Models)
	}

	// Enabling slot identity (runner.welcome with local_models_variant_upgrade) triggers runtimeChanged
	// and lets PiCatalog collapse physical Pi entry to ONE logical slot entry.
	for len(runtimeChangedCh) > 0 {
		<-runtimeChangedCh
	}
	lib.SetSlotIdentityEnabled(true)
	select {
	case <-runtimeChangedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for runtimeChanged on false -> true transition")
	}
	merged := catalog.Merge(piDiag, nil, PiCapabilities{}, lib.Snapshot())
	if len(merged[0].Models) != 1 || merged[0].Models[0].ID != slotPi || merged[0].Models[0].Label != "Qwen4 35B-A3B" || !merged[0].Models[0].IsDefault {
		t.Fatalf("merged Pi catalog = %+v", merged[0].Models)
	}

	// Switch on disk to the new variant (old removed).
	newRow := model(newID, "loaded")
	newRow["pi_model"] = newPi
	newRow["slot_id"] = "qwen4-35b-a3b"
	newRow["display_name"] = "Qwen4 35B-A3B"
	newRow["engine"] = "polystrata"
	newRow["context_tokens"] = 131072
	fake.write("status.json", status(newRow))
	snap2 := lib.Refresh(context.Background())

	gotNew := modelState(snap2, newID)
	if gotNew == nil || gotNew.SlotPiModel != slotPi {
		t.Fatalf("new row slot_pi_model = %+v", gotNew)
	}
	// Legacy physical pi_model from before switch is preserved in legacy_pi_models.
	foundOldLegacy := false
	for _, legacy := range gotNew.LegacyPiModels {
		if legacy == oldPi {
			foundOldLegacy = true
		}
	}
	if !foundOldLegacy {
		t.Fatalf("expected oldPi %q in legacy_pi_models %+v", oldPi, gotNew.LegacyPiModels)
	}

	// Both stable slotPi AND legacy oldPi resolve to newPi for Pi invocation,
	// context window, and managed Pi binding!
	for _, selector := range []string{slotPi, oldPi, newPi} {
		if resolved := lib.ResolveActivePiModel(selector); resolved != newPi {
			t.Fatalf("ResolveActivePiModel(%q) = %q, want %q", selector, resolved, newPi)
		}
		binding := lib.ResolvePiModel(selector)
		if binding.CatalogWindow != 131072 {
			t.Fatalf("ResolvePiModel(%q).CatalogWindow = %d, want 131072", selector, binding.CatalogWindow)
		}
		if binding.Directory == "" {
			t.Fatalf("ResolvePiModel(%q).Directory returned empty", selector)
		}
		if gotSel := binding.Selector(selector); gotSel != newPi {
			t.Fatalf("ResolvePiModel(%q).Selector(%q) = %q, want %q", selector, selector, gotSel, newPi)
		}
	}

	// When slot identity is disabled (older Agent Service or disconnect),
	// SetSlotIdentityEnabled(false) triggers runtimeChanged (true -> false),
	// Snapshot strips SlotPiModel, and PiCatalog republishes physical newPi only.
	for len(runtimeChangedCh) > 0 {
		<-runtimeChangedCh
	}
	lib.SetSlotIdentityEnabled(false)
	select {
	case <-runtimeChangedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for runtimeChanged on true -> false transition")
	}
	downgradedSnap := lib.Snapshot()
	if downgradedSnap == nil || downgradedSnap.Models[0].SlotPiModel != "" || len(downgradedSnap.Models[0].LegacyPiModels) != 0 {
		t.Fatalf("expected stripped slot identity on disabled snapshot, got %+v", downgradedSnap)
	}
	downgradedMerged := catalog.Merge([]provider.RuntimeDiagnostic{{
		Type:   "pi",
		Status: "ready",
		Models: []provider.RuntimeModel{{ID: newPi, Label: "Qwen4 35B GSQ-IQ3S", IsDefault: true}},
	}}, nil, PiCapabilities{}, downgradedSnap)
	if len(downgradedMerged[0].Models) != 1 || downgradedMerged[0].Models[0].ID != newPi || IsSlotPiModel(downgradedMerged[0].Models[0].ID) {
		t.Fatalf("downgraded Pi catalog leaked slot selector: %+v", downgradedMerged[0].Models)
	}
}

func TestColdStartDiskFallbackResolvesSlotAndLegacyAliases(t *testing.T) {
	t.Parallel()
	fake := newFakeTool(t)
	stateDir := fake.tool.StateDirectory

	slotID := "qwen4-35b-a3b"
	oldPi := "localmodels-lib-qwen4-35b-a3b-q4-k-m/Qwen4-35B-Q4_K_M"
	newPi := "localmodels-lib-qwen4-35b-a3b-gsq-iq3s/Qwen4-35B-GSQ-IQ3S"
	slotPi := SlotPiModelID(slotID)

	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer engine.Close()

	keyFile := filepath.Join(stateDir, "api.key")
	if err := os.WriteFile(keyFile, []byte("secret-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSlotAliases(stateDir, map[string][]string{
		slotID: {oldPi, newPi},
	})
	runtimeIndex := map[string]any{
		"schema": "localmodels.runtime-index/v1",
		"models": []any{
			map[string]any{
				"id":          "qwen4-35b-a3b:gsq-iq3s",
				"state":       "loaded",
				"engine":      "llama.cpp",
				"pi_model":    newPi,
				"base_url":    engine.URL + "/v1",
				"health_url":  engine.URL + "/health",
				"served_name": "Qwen4-35B-GSQ-IQ3S",
				"pi_spec": map[string]any{
					"provider":       "localmodels-lib-qwen4-35b-a3b-gsq-iq3s",
					"model":          "Qwen4-35B-GSQ-IQ3S",
					"pi_model":       newPi,
					"name":           "Qwen4 35B-A3B",
					"api":            "openai-completions",
					"base_url":       engine.URL + "/v1",
					"context_tokens": 131072,
					"api_key_file":   keyFile,
				},
			},
		},
	}
	encodedIdx, err := json.Marshal(runtimeIndex)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "runtime-index.json"), encodedIdx, 0o600); err != nil {
		t.Fatal(err)
	}

	lib := newEnsureLibrary(t, fake, 0)
	lib.healthCheck = func(context.Context, string) bool { return true }
	lib.backgroundRefresh = func() {}

	// Before Refresh (l.current == nil), EnsureLoaded via legacy oldPi must take disk fast path with 0 Python calls.
	if err := lib.EnsureLoaded(t.Context(), oldPi); err != nil {
		t.Fatalf("cold-start EnsureLoaded(oldPi) failed: %v", err)
	}
	if calls := recordedCalls(fake); len(calls) != 0 {
		t.Fatalf("expected 0 Python executions on cold-start disk fast path, got %v", calls)
	}

	// Still with l.current == nil, every lookup must resolve BOTH oldPi and slotPi to newPi!
	for _, selector := range []string{oldPi, slotPi} {
		if got := lib.ResolveActivePiModel(selector); got != newPi {
			t.Fatalf("cold-start ResolveActivePiModel(%q) = %q, want %q", selector, got, newPi)
		}
		binding := lib.ResolvePiModel(selector)
		if binding.Directory == "" {
			t.Fatalf("cold-start ResolvePiModel(%q).Directory returned empty", selector)
		}
		if gotSel := binding.Selector(selector); gotSel != newPi {
			t.Fatalf("cold-start ResolvePiModel(%q).Selector(%q) = %q, want %q", selector, selector, gotSel, newPi)
		}
		if binding.Engine != "llama.cpp" {
			t.Fatalf("cold-start ResolvePiModel(%q).Engine = %q, want llama.cpp", selector, binding.Engine)
		}
	}
}

func TestSupportsSlotVariantsRequiresVersionAtLeast1_0(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		raw  string
		want bool
	}{
		{name: "below 1.0 rejected", raw: `"0.9"`, want: false},
		{name: "0.0 rejected", raw: `"0.0"`, want: false},
		{name: "1.0 accepted", raw: `"1.0"`, want: true},
		{name: "1.2 accepted", raw: `"1.2"`, want: true},
		{name: "bool true accepted", raw: `true`, want: true},
		{name: "bool false rejected", raw: `false`, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			manifest := `{"schemaVersion":1,"version":"0.2.8","capabilities":{"slotVariants":` + tc.raw + `}}`
			if err := os.WriteFile(filepath.Join(dir, "tool.json"), []byte(manifest), 0o600); err != nil {
				t.Fatal(err)
			}
			tool := &Tool{ModuleDirectory: dir}
			if got := tool.SupportsSlotVariants(); got != tc.want {
				t.Fatalf("SupportsSlotVariants(%s) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestSupportsSlotVariantsKitHTTPRequiresAtLeast1_1(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name           string
		kitHTTP        bool
		manifest       string
		compat         string
		withSwitchFile bool
		want           bool
	}{
		{
			name:           "kit HTTP 1.0 with library_switch.py rejected",
			kitHTTP:        true,
			manifest:       `{"schemaVersion":1,"version":"0.2.10rc2","capabilities":{"slotVariants":"1.0"},"assets":{"localmodels/library_switch.py":"sha256:abc"}}`,
			withSwitchFile: true,
			want:           false,
		},
		{
			name:           "kit HTTP omitted capability with library_switch.py rejected",
			kitHTTP:        true,
			manifest:       `{"schemaVersion":1,"version":"0.2.10rc2","assets":{"localmodels/library_switch.py":"sha256:abc"}}`,
			withSwitchFile: true,
			want:           false,
		},
		{
			name:           "kit HTTP compatibility.json 1.0 rejected",
			kitHTTP:        true,
			compat:         `{"capabilities":{"slotVariants":"1.0"}}`,
			withSwitchFile: true,
			want:           false,
		},
		{
			name:     "kit HTTP 1.1 accepted",
			kitHTTP:  true,
			manifest: `{"schemaVersion":1,"version":"0.2.10rc3","capabilities":{"slotVariants":"1.1"}}`,
			want:     true,
		},
		{
			name:    "kit HTTP compatibility.json 1.1 accepted",
			kitHTTP: true,
			compat:  `{"capabilities":{"slotVariants":"1.1"}}`,
			want:    true,
		},
		{
			name:     "kit HTTP 2.0 accepted",
			kitHTTP:  true,
			manifest: `{"schemaVersion":1,"version":"0.3.0","capabilities":{"slotVariants":"2.0"}}`,
			want:     true,
		},
		{
			name:     "legacy CLI 1.0 still accepted",
			kitHTTP:  false,
			manifest: `{"schemaVersion":1,"version":"0.2.8","capabilities":{"slotVariants":"1.0"}}`,
			want:     true,
		},
		{
			name:           "legacy CLI falls back to library_switch.py",
			kitHTTP:        false,
			withSwitchFile: true,
			want:           true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			pkgDir := filepath.Join(dir, "localmodels")
			if err := os.MkdirAll(pkgDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if tc.kitHTTP {
				if err := os.WriteFile(filepath.Join(pkgDir, "model_server.py"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(pkgDir, "model_management.py"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.withSwitchFile {
				if err := os.WriteFile(filepath.Join(pkgDir, "library_switch.py"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.manifest != "" {
				if err := os.WriteFile(filepath.Join(dir, "tool.json"), []byte(tc.manifest), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.compat != "" {
				if err := os.WriteFile(filepath.Join(pkgDir, "compatibility.json"), []byte(tc.compat), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			tool := &Tool{ModuleDirectory: dir}
			if got := tool.SupportsSlotVariants(); got != tc.want {
				t.Fatalf("SupportsSlotVariants() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestModelSourceApplyWithSavedOldLocalModelIDAfterVariantSwitch(t *testing.T) {
	t.Parallel()
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer engine.Close()

	fake := newFakeTool(t)
	slotID := "qwen4-35b-a3b"
	oldID := "qwen4-35b-a3b:q4_k_m"
	newID := "qwen4-35b-a3b:gsq-iq3s"
	oldPi := "localmodels-lib-qwen4-35b-a3b-q4-k-m/Qwen4-35B-Q4_K_M"
	newPi := "localmodels-lib-qwen4-35b-a3b-gsq-iq3s/Qwen4-35B-GSQ-IQ3S"
	slotPi := SlotPiModelID(slotID)
	customID := "custom-user-model:q4"

	keyFile := filepath.Join(fake.tool.StateDirectory, "api.key")
	if err := os.WriteFile(keyFile, []byte("secret-key"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Start with the old variant installed in the curated slot, plus an unaliased custom model.
	oldRow := model(oldID, "loaded")
	oldRow["slot_id"] = slotID
	oldRow["display_name"] = "Qwen4 35B-A3B"
	oldRow["pi_model"] = oldPi
	oldRow["endpoint"] = map[string]any{"base_url": engine.URL + "/v1", "model": "Qwen4-35B-Q4_K_M"}

	customRow := model(customID, "idle")
	customRow["pi_model"] = "localmodels-lib-custom-user-model-q4/Custom"
	fake.write("status.json", status(oldRow, customRow))

	lib := newLibrary(t, fake, &recorder{}, 10*time.Millisecond)
	lib.healthCheck = func(context.Context, string) bool { return true }
	lib.Refresh(context.Background())

	// 2. Simulate completed variant switch: old physical row & files removed; new variant active and loaded.
	newRow := model(newID, "loaded")
	newRow["slot_id"] = slotID
	newRow["display_name"] = "Qwen4 35B-A3B"
	newRow["pi_model"] = newPi
	newRow["endpoint"] = map[string]any{
		"base_url": engine.URL + "/v1",
		"model":    "Qwen4-35B-GSQ-IQ3S",
	}
	newRow["pi_spec"] = map[string]any{
		"provider":       "localmodels-lib-qwen4-35b-a3b-gsq-iq3s",
		"model":          "Qwen4-35B-GSQ-IQ3S",
		"pi_model":       newPi,
		"name":           "Qwen4 35B-A3B",
		"api":            "openai-completions",
		"base_url":       engine.URL + "/v1",
		"context_tokens": 131072,
		"api_key_file":   keyFile,
	}
	fake.write("status.json", status(newRow, customRow))
	lib.Refresh(context.Background())

	// Verify warm resolution maps oldID -> newID while leaving custom models unaliased.
	if got := lib.ResolveActiveModelID(oldID); got != newID {
		t.Fatalf("ResolveActiveModelID(%q) = %q, want %q", oldID, got, newID)
	}
	if got := lib.ResolveActiveModelID(customID); got != customID {
		t.Fatalf("custom model must not be aliased: got %q, want %q", got, customID)
	}
	if got := lib.ResolveActiveModelID("unknown-custom:q4"); got != "unknown-custom:q4" {
		t.Fatalf("unknown model must pass through unchanged: got %q", got)
	}

	// EnsureLoadedByID and FastLoadedSpecsForApply must succeed using the saved old physical ID.
	if err := lib.EnsureLoadedByID(context.Background(), oldID); err != nil {
		t.Fatalf("EnsureLoadedByID(oldID) error = %v", err)
	}
	specs, preferredPi, ok := lib.FastLoadedSpecsForApply(context.Background(), oldID)
	if !ok || len(specs) == 0 || preferredPi != newPi {
		t.Fatalf("FastLoadedSpecsForApply(oldID) = (len=%d, %q, %v), want preferredPi=%q, ok=true", len(specs), preferredPi, ok, newPi)
	}

	// ModelSource.Apply with saved old LocalModelID must succeed without MODEL_UNKNOWN or target_mismatch
	// once runner.welcome has enabled slot identity.
	lib.SetSlotIdentityEnabled(true)
	ms := NewModelSource(ModelSourceOptions{
		StateDirectory:  fake.tool.StateDirectory,
		Tool:            &fake.tool,
		Library:         lib,
		LibrarySnapshot: lib.Snapshot,
		Environment:     map[string]string{"LOCALMODELS_FAKE_TOOL": "1", "PATH": os.Getenv("PATH")},
		JobDirectory:    filepath.Join(t.TempDir(), "jobs"),
		OnApplied: func(context.Context) map[string][]RuntimeModelOption {
			return map[string][]RuntimeModelOption{
				"pi": {{ID: slotPi, IsDefault: true}},
			}
		},
	})
	defer ms.Close()

	gotStatus, err := ms.Apply(context.Background(), ModelSourceApply{
		Mode:         "local",
		Runtime:      "pi",
		LocalModelID: oldID,
	})
	if err != nil {
		t.Fatalf("ModelSource.Apply(oldID) error = %v", err)
	}
	if gotStatus.Mode != "local" || gotStatus.RuntimeModel != slotPi {
		t.Fatalf("ModelSource.Apply(oldID) = %+v, want mode=local runtime_model=%q", gotStatus, slotPi)
	}
}

func TestColdStartModelSourceApplyWithSavedOldLocalModelID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		withModelIDs bool
	}{
		{name: "slot_aliases_with_model_ids", withModelIDs: true},
		{name: "legacy_slot_aliases_without_model_ids", withModelIDs: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))
			defer engine.Close()

			fake := newFakeTool(t)
			stateDir := fake.tool.StateDirectory
			slotID := "qwen4-35b-a3b"
			oldID := "qwen4-35b-a3b:q4_k_m"
			newID := "qwen4-35b-a3b:gsq-iq3s"
			oldPi := "localmodels-lib-qwen4-35b-a3b-q4-k-m/Qwen4-35B-Q4_K_M"
			newPi := "localmodels-lib-qwen4-35b-a3b-gsq-iq3s/Qwen4-35B-GSQ-IQ3S"

			keyFile := filepath.Join(stateDir, "api.key")
			if err := os.WriteFile(keyFile, []byte("secret-key"), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.withModelIDs {
				writeSlotAliasesSnapshot(stateDir, slotAliasesSnapshot{
					aliases:  map[string][]string{slotID: {oldPi, newPi}},
					modelIDs: map[string][]string{slotID: {oldID, newID}},
				})
			} else {
				// Simulate older slot-aliases.json without model_ids field; must still resolve via provider prefix.
				writeSlotAliases(stateDir, map[string][]string{
					slotID: {oldPi, newPi},
				})
			}

			runtimeIndex := map[string]any{
				"schema": "localmodels.runtime-index/v1",
				"models": []any{
					map[string]any{
						"id":          newID,
						"state":       "loaded",
						"engine":      "llama.cpp",
						"pi_model":    newPi,
						"base_url":    engine.URL + "/v1",
						"health_url":  engine.URL + "/health",
						"served_name": "Qwen4-35B-GSQ-IQ3S",
						"pi_spec": map[string]any{
							"provider":       "localmodels-lib-qwen4-35b-a3b-gsq-iq3s",
							"model":          "Qwen4-35B-GSQ-IQ3S",
							"pi_model":       newPi,
							"name":           "Qwen4 35B-A3B",
							"api":            "openai-completions",
							"base_url":       engine.URL + "/v1",
							"context_tokens": 131072,
							"api_key_file":   keyFile,
						},
					},
				},
			}
			encodedIdx, err := json.Marshal(runtimeIndex)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(stateDir, "runtime-index.json"), encodedIdx, 0o600); err != nil {
				t.Fatal(err)
			}

			lib := newEnsureLibrary(t, fake, 0)
			lib.healthCheck = func(context.Context, string) bool { return true }
			lib.backgroundRefresh = func() {}

			// l.current is nil (cold start after restart): resolve + apply must succeed with 0 Python forks!
			if got := lib.ResolveActiveModelID(oldID); got != newID {
				t.Fatalf("cold-start ResolveActiveModelID(%q) = %q, want %q", oldID, got, newID)
			}
			if err := lib.EnsureLoadedByID(t.Context(), oldID); err != nil {
				t.Fatalf("cold-start EnsureLoadedByID(oldID) error = %v", err)
			}
			specs, preferredPi, ok := lib.FastLoadedSpecsForApply(t.Context(), oldID)
			if !ok || len(specs) == 0 || preferredPi != newPi {
				t.Fatalf("cold-start FastLoadedSpecsForApply(oldID) = (len=%d, %q, %v), want preferredPi=%q, ok=true", len(specs), preferredPi, ok, newPi)
			}

			ms := NewModelSource(ModelSourceOptions{
				StateDirectory: stateDir,
				Tool:           &fake.tool,
				Library:        lib,
				Environment:    map[string]string{"LOCALMODELS_FAKE_TOOL": "1", "PATH": os.Getenv("PATH")},
				JobDirectory:   filepath.Join(t.TempDir(), "jobs"),
				OnApplied: func(context.Context) map[string][]RuntimeModelOption {
					return map[string][]RuntimeModelOption{
						"pi": {{ID: newPi, IsDefault: true}},
					}
				},
			})
			defer ms.Close()

			gotStatus, err := ms.Apply(t.Context(), ModelSourceApply{
				Mode:         "local",
				Runtime:      "pi",
				LocalModelID: oldID,
			})
			if err != nil {
				t.Fatalf("cold-start ModelSource.Apply(oldID) error = %v", err)
			}
			if gotStatus.Mode != "local" || gotStatus.RuntimeModel != newPi {
				t.Fatalf("cold-start ModelSource.Apply(oldID) = %+v, want mode=local runtime_model=%q", gotStatus, newPi)
			}
			if calls := recordedCalls(fake); len(calls) != 0 {
				t.Fatalf("expected 0 Python executions on cold-start old-ID ModelSource.Apply, got %v", calls)
			}
		})
	}
}

func TestSlotAliasesPersistUpTo256LocallyWhileCappingWireAt32(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	const slotID = "qwen4-35b-a3b"
	aliases := make([]string, 0, 40)
	for i := range 40 {
		aliases = append(aliases, fmt.Sprintf("localmodels-lib-qwen4-v%02d/Qwen4-V%02d", i, i))
	}
	writeSlotAliases(stateDir, map[string][]string{slotID: aliases})
	loaded := readSlotAliases(stateDir)
	if len(loaded[slotID]) != 40 {
		t.Fatalf("readSlotAliases len = %d, want 40", len(loaded[slotID]))
	}
	lib := &Library{
		toolHandle: NewToolHandle(&Tool{StateDirectory: stateDir}),
	}
	snap := &wire.LocalModelsSnapshot{
		Available: true,
		Models: []wire.LocalModel{{
			ID:      "qwen4-35b-a3b:v40",
			SlotID:  slotID,
			State:   "loaded",
			PiModel: "localmodels-lib-qwen4-v40/Qwen4-V40",
		}},
	}
	lib.mu.Lock()
	persisted, changed := lib.populateSlotIdentityLocked(snap)
	lib.mu.Unlock()
	if !changed || len(persisted.aliases[slotID]) != 41 {
		t.Fatalf("persisted aliases len = %d (changed=%v), want 41", len(persisted.aliases[slotID]), changed)
	}
	if len(snap.Models[0].LegacyPiModels) != maxLegacyPiModelsSlot {
		t.Fatalf("wire LegacyPiModels len = %d, want capped at %d", len(snap.Models[0].LegacyPiModels), maxLegacyPiModelsSlot)
	}
}
