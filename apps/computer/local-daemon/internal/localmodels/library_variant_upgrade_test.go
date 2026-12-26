package localmodels

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func fileExistsForTest(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func writeSlotVariantsCapableKit(t *testing.T, fake *fakeTool) {
	t.Helper()
	manifest := `{
		"schemaVersion": 1,
		"version": "0.2.8",
		"compatibility": {"cliContract": "3.3"},
		"capabilities": {"slotVariants": "1.0", "engineUpgrade": "1.0", "library": "2.1"}
	}`
	if err := os.WriteFile(filepath.Join(fake.tool.ModuleDirectory, "tool.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
}

func modelWithVariantUpdate(id, targetID, state, policy string, fitsCoexist, fitsReplace bool) map[string]any {
	row := model(id, state)
	row["slot_id"] = "qwen4-35b-a3b"
	row["display_name"] = "Qwen4 35B-A3B"
	row["catalog_status"] = "deprecated"
	row["pi_model"] = "localmodels-lib-qwen4-old/Qwen4-Old"
	row["variant_update"] = map[string]any{
		"available":               true,
		"policy":                  policy,
		"reason_code":             "recommended_variant_changed",
		"target_model_id":         targetID,
		"benefit_codes":           []any{"smaller_footprint", "faster_speed"},
		"download_bytes":          14_000_000_000,
		"reused_bytes":            0,
		"coexist_disk_need_bytes": 15_000_000_000,
		"replace_disk_need_bytes": 15_000_000_000,
		"reclaimable_old_bytes":   20_000_000_000,
		"disk_free_bytes":         10_000_000_000,
		"disk_fits_coexist":       fitsCoexist,
		"disk_fits_replace":       fitsReplace,
		"resumable_bytes":         0,
		"paused":                  false,
		"staged_ready":            false,
	}
	return row
}

func TestVariantUpgradeBackgroundStageWaitingForIdleAutoSwitchAndResumeUpdate(t *testing.T) {
	fake := newFakeTool(t)
	writeSlotVariantsCapableKit(t, fake)

	oldID := "qwen4-35b-a3b:q4_k_m"
	newID := "qwen4-35b-a3b:gsq-iq3s"
	oldRow := modelWithVariantUpdate(oldID, newID, "loaded", "optional", true, true)
	fake.write("status.json", status(oldRow))
	if err := WriteResumeLocalModels(fake.tool.StateDirectory, []string{oldID}); err != nil {
		t.Fatal(err)
	}

	afterRow := model(newID, "loaded")
	afterRow["slot_id"] = "qwen4-35b-a3b"
	afterRow["display_name"] = "Qwen4 35B-A3B"
	afterRow["catalog_status"] = "active"
	afterRow["pi_model"] = "localmodels-lib-qwen4-new/Qwen4-New"
	afterStatus, _ := json.Marshal(status(afterRow))

	stageGate := filepath.Join(fake.state, "gate-stage")
	if err := os.WriteFile(stageGate, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}

	fake.script("switch-stage", fakeScript{
		Lines: []fakeLine{
			{Line: json.RawMessage(`{"type":"phase","phase":"preflight","from_model":"` + oldID + `","to_model":"` + newID + `"}`)},
			{Line: json.RawMessage(`{"type":"phase","phase":"download","from_model":"` + oldID + `","to_model":"` + newID + `"}`)},
			{Line: json.RawMessage(`{"type":"progress","phase":"download","done_bytes":7000000000,"total_bytes":14000000000,"percent":50,"bytes_per_sec":50000000}`)},
			{WaitFile: "gate-stage", Line: json.RawMessage(`{"type":"phase","phase":"verify","from_model":"` + oldID + `","to_model":"` + newID + `"}`)},
			{Line: json.RawMessage(`{"type":"result","ok":true,"from_model":"` + oldID + `","to_model":"` + newID + `","staged":true,"switched":false,"removed_old":false,"space_saver":false,"reused_bytes":0,"reclaimed_bytes":0}`)},
		},
	})
	fake.script("switch-apply", fakeScript{
		Lines: []fakeLine{
			{Line: json.RawMessage(`{"type":"phase","phase":"switch","from_model":"` + oldID + `","to_model":"` + newID + `"}`)},
			{Line: json.RawMessage(`{"type":"phase","phase":"cleanup","from_model":"` + oldID + `","to_model":"` + newID + `"}`)},
			{Line: json.RawMessage(`{"type":"result","ok":true,"from_model":"` + oldID + `","to_model":"` + newID + `","staged":true,"switched":true,"removed_old":true,"space_saver":false,"reused_bytes":0,"reclaimed_bytes":20000000000}`)},
		},
		StatusAfter: afterStatus,
	})

	record := &recorder{}
	lib := newLibrary(t, fake, record, 10*time.Millisecond)
	lib.Refresh(context.Background())

	// Hold an active inference lease while staging runs.
	releaseLease := lib.AcquireUse(SlotPiModelID("qwen4-35b-a3b"))

	refusal, answered := lib.Act(context.Background(), Action{Name: ActionUpgradeVariant, Model: oldID}, soon())
	if !answered || refusal != nil {
		t.Fatalf("Act(upgrade_variant) = (%+v, %v), want accepted", refusal, answered)
	}

	// Verify old model stays loaded while overlay shows downloading + progress.
	waitFor(t, "variant download overlay while old stays loaded", func() bool {
		row := modelState(record.last(), oldID)
		return row != nil && row.State == "loaded" && row.VariantUpdate != nil &&
			row.VariantUpdate.UpgradeState == variantUpgradeStateDownloading &&
			row.VariantUpdate.Progress != nil && row.VariantUpdate.Progress.DoneBytes == 7000000000
	})

	// Finish staging: with active lease held, overlay must enter waiting_for_idle.
	_ = os.Remove(stageGate)
	waitFor(t, "variant waiting_for_idle after stage completes", func() bool {
		row := modelState(record.last(), oldID)
		return row != nil && row.State == "loaded" && row.VariantUpdate != nil &&
			row.VariantUpdate.UpgradeState == variantUpgradeStateWaitingForIdle
	})

	// Releasing the last inference lease must automatically trigger --apply-staged!
	releaseLease()
	waitFor(t, "automatic apply-staged switch completes", func() bool {
		row := modelState(record.last(), newID)
		return row != nil && row.State == "loaded" && modelState(record.last(), oldID) == nil
	})

	// Verify resume-models.json migrated from oldID to newID and old pi_model was recorded in slot-aliases.json.
	resumed, hasResume := ReadResumeLocalModels(fake.tool.StateDirectory)
	if !hasResume || len(resumed) != 1 || resumed[0] != newID {
		t.Fatalf("resume-models.json = %v (present=%v), want [%s]", resumed, hasResume, newID)
	}
	if resolved := lib.ResolveActivePiModel("localmodels-lib-qwen4-old/Qwen4-Old"); resolved != "localmodels-lib-qwen4-new/Qwen4-New" {
		t.Fatalf("legacy alias did not resolve to new variant: %q", resolved)
	}
}

func TestVariantUpgradeDiskPreCheckAndSpaceSaverFlow(t *testing.T) {
	fake := newFakeTool(t)
	writeSlotVariantsCapableKit(t, fake)

	oldID := "qwen4-35b-a3b:q4_k_m"
	newID := "qwen4-35b-a3b:gsq-iq3s"
	oldRow := modelWithVariantUpdate(oldID, newID, "idle", "optional", false, true)
	fake.write("status.json", status(oldRow))

	afterRow := model(newID, "idle")
	afterRow["slot_id"] = "qwen4-35b-a3b"
	afterRow["catalog_status"] = "active"
	afterStatus, _ := json.Marshal(status(afterRow))

	fake.script("switch-space-saver", fakeScript{
		Lines: []fakeLine{
			{Line: json.RawMessage(`{"type":"phase","phase":"reclaim","from_model":"` + oldID + `","to_model":"` + newID + `"}`)},
			{Line: json.RawMessage(`{"type":"phase","phase":"download","from_model":"` + oldID + `","to_model":"` + newID + `"}`)},
			{Line: json.RawMessage(`{"type":"result","ok":true,"from_model":"` + oldID + `","to_model":"` + newID + `","staged":false,"switched":true,"removed_old":true,"space_saver":true,"reused_bytes":0,"reclaimed_bytes":20000000000}`)},
		},
		StatusAfter: afterStatus,
	})

	record := &recorder{}
	lib := newLibrary(t, fake, record, 10*time.Millisecond)
	lib.Refresh(context.Background())

	// Coexist mode must refuse with DISK_INSUFFICIENT + space_saver_possible=true before touching old variant.
	refusal, answered := lib.Act(context.Background(), Action{Name: ActionUpgradeVariant, Model: oldID}, soon())
	if !answered || refusal == nil || refusal.Code != "DISK_INSUFFICIENT" {
		t.Fatalf("coexist refusal = (%+v, %v), want DISK_INSUFFICIENT", refusal, answered)
	}
	if refusal.SpaceSaverPossible == nil || !*refusal.SpaceSaverPossible || refusal.ReclaimableOldBytes == nil || *refusal.ReclaimableOldBytes != 20_000_000_000 {
		t.Fatalf("expected space_saver_possible=true & reclaimable_old_bytes, got %+v", refusal)
	}

	// Space-saver mode (replace_first=true) succeeds.
	refusal, answered = lib.Act(context.Background(), Action{Name: ActionUpgradeVariant, Model: oldID, ReplaceFirst: true}, soon())
	if !answered || refusal != nil {
		t.Fatalf("space-saver Act = (%+v, %v), want accepted", refusal, answered)
	}
	waitFor(t, "space-saver switch completes", func() bool {
		return modelState(record.last(), newID) != nil
	})
}

func TestVariantUpgradePauseAndCancelPreserveOldVariant(t *testing.T) {
	fake := newFakeTool(t)
	writeSlotVariantsCapableKit(t, fake)

	oldID := "qwen4-35b-a3b:q4_k_m"
	newID := "qwen4-35b-a3b:gsq-iq3s"
	oldRow := modelWithVariantUpdate(oldID, newID, "loaded", "optional", true, true)
	fake.write("status.json", status(oldRow))

	pauseGate := filepath.Join(fake.state, "gate-pause")
	if err := os.WriteFile(pauseGate, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}

	fake.script("switch-stage", fakeScript{
		Lines: []fakeLine{
			{Line: json.RawMessage(`{"type":"phase","phase":"download","from_model":"` + oldID + `","to_model":"` + newID + `"}`)},
			{Line: json.RawMessage(`{"type":"progress","phase":"download","done_bytes":4200000000,"total_bytes":14000000000,"percent":30,"bytes_per_sec":40000000}`)},
			{WaitFile: "gate-pause", Line: json.RawMessage(`{"type":"error","ok":false,"code":"CANCELLED","message":"paused","rolled_back":false,"old_intact":true}`)},
		},
		Exit: 130,
	})
	fake.script("cancel-keep-partial", fakeScript{
		Lines: []fakeLine{
			{Line: json.RawMessage(`{"schema":"localmodels.library-event/v1","event":"result","ok":true}`)},
		},
	})
	fake.script("cancel", fakeScript{
		Lines: []fakeLine{
			{Line: json.RawMessage(`{"schema":"localmodels.library-event/v1","event":"result","ok":true}`)},
		},
	})

	record := &recorder{}
	lib := newLibrary(t, fake, record, 10*time.Millisecond)
	lib.Refresh(context.Background())

	refusal, answered := lib.Act(context.Background(), Action{Name: ActionUpgradeVariant, Model: oldID}, soon())
	if !answered || refusal != nil {
		t.Fatalf("Act(upgrade_variant) = (%+v, %v), want accepted", refusal, answered)
	}
	waitFor(t, "downloading progress observed", func() bool {
		row := modelState(record.last(), oldID)
		return row != nil && row.VariantUpdate != nil && row.VariantUpdate.Progress != nil && row.VariantUpdate.Progress.DoneBytes == 4200000000
	})

	// Pause preserves resumable bytes and marks paused without failing.
	refusal, answered = lib.Act(context.Background(), Action{Name: ActionPauseVariantUpgrade, Model: oldID}, soon())
	if !answered || refusal != nil {
		t.Fatalf("Act(pause_variant_upgrade) = (%+v, %v), want accepted", refusal, answered)
	}
	_ = os.Remove(pauseGate)
	waitFor(t, "paused state with resumable bytes", func() bool {
		row := modelState(record.last(), oldID)
		return row != nil && row.State == "loaded" && row.VariantUpdate != nil &&
			row.VariantUpdate.UpgradeState == variantUpgradeStatePaused &&
			row.VariantUpdate.ResumableBytes != nil && *row.VariantUpdate.ResumableBytes == 4200000000
	})

	// Cancel clears paused notice and keeps old variant loaded.
	refusal, answered = lib.Act(context.Background(), Action{Name: ActionCancelVariantUpgrade, Model: oldID}, soon())
	if !answered || refusal != nil {
		t.Fatalf("Act(cancel_variant_upgrade) = (%+v, %v), want accepted", refusal, answered)
	}
	waitFor(t, "cancelled clears overlay and keeps old loaded", func() bool {
		row := modelState(record.last(), oldID)
		return row != nil && row.State == "loaded" && row.VariantUpdate != nil && row.VariantUpdate.UpgradeState == ""
	})
}

func TestVariantUpgradeUnsupportedOnLegacyKit(t *testing.T) {
	fake := newFakeTool(t)
	fake.write("status.json", status(model(testModel, "idle")))
	lib := newLibrary(t, fake, &recorder{}, 10*time.Millisecond)
	lib.Refresh(context.Background())

	refusal, answered := lib.Act(context.Background(), Action{Name: ActionUpgradeVariant, Model: testModel, TargetModel: "other:Q4"}, soon())
	if !answered || refusal == nil || refusal.Code != CodeVariantUpgradeUnsupported {
		t.Fatalf("legacy kit refusal = (%+v, %v), want %s", refusal, answered, CodeVariantUpgradeUnsupported)
	}
}

func TestStartVariantUpgradeRefusesWhenToolLacksSlotVariantsEvenIfSnapshotHasMetadata(t *testing.T) {
	oldID := "qwen4-35b-a3b:q4_k_m"
	newID := "qwen4-35b-a3b:gsq-iq3s"

	cases := []struct {
		name     string
		manifest string
	}{
		{
			name:     "explicit_slotVariants_false",
			manifest: `{"schemaVersion":1,"version":"0.2.8","compatibility":{"cliContract":"3.3"},"capabilities":{"slotVariants":false,"engineUpgrade":"1.0","library":"2.1"}}`,
		},
		{
			name:     "omitted_slotVariants_without_switch_asset",
			manifest: `{"schemaVersion":1,"version":"0.2.7","compatibility":{"cliContract":"3.2"},"capabilities":{"engineUpgrade":"1.0","library":"2.1"}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeTool(t)
			if err := os.WriteFile(filepath.Join(fake.tool.ModuleDirectory, "tool.json"), []byte(tc.manifest), 0o600); err != nil {
				t.Fatal(err)
			}

			oldRow := modelWithVariantUpdate(oldID, newID, "loaded", "optional", true, true)
			oldRow["variant_update"].(map[string]any)["paused"] = true
			oldRow["variant_update"].(map[string]any)["staged_ready"] = true
			payload := status(oldRow)
			payload["slots"] = []any{
				map[string]any{
					"slot_id":         "qwen4-35b-a3b",
					"display_name":    "Qwen4 35B-A3B",
					"active_model_id": oldID,
					"catalog_status":  "deprecated",
					"variant_update":  oldRow["variant_update"],
				},
			}
			fake.write("status.json", payload)

			record := &recorder{}
			lib := newLibrary(t, fake, record, 10*time.Millisecond)
			snap := lib.Refresh(context.Background())
			if !snap.Available || len(snap.Slots) == 0 {
				t.Fatalf("expected cached snapshot with slot metadata, got available=%v slots=%d", snap.Available, len(snap.Slots))
			}
			if row := modelState(snap, oldID); row == nil || row.SlotID == "" || row.VariantUpdate == nil {
				t.Fatalf("expected cached model row with slot_id and variant_update, got %+v", row)
			}

			for _, action := range []Action{
				{Name: ActionUpgradeVariant, Model: oldID},
				{Name: ActionPauseVariantUpgrade, Model: oldID},
				{Name: ActionCancelVariantUpgrade, Model: oldID},
			} {
				refusal, answered := lib.Act(context.Background(), action, soon())
				if !answered || refusal == nil || refusal.Code != CodeVariantUpgradeUnsupported {
					t.Fatalf("Act(%s) = (%+v, %v), want %s", action.Name, refusal, answered, CodeVariantUpgradeUnsupported)
				}
			}

			for _, call := range recordedCalls(fake) {
				if strings.Contains(call, "switch") || strings.Contains(call, "cancel") {
					t.Fatalf("unsupported kit must never invoke library switch or cancel, calls=%v", recordedCalls(fake))
				}
			}
		})
	}
}

func TestVariantUpgradeKitHTTPRequiresSlotVariants1_1(t *testing.T) {
	oldID := "qwen4-35b-a3b:q4_k_m"
	newID := "qwen4-35b-a3b:gsq-iq3s"
	const (
		readToken = "rrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrr"
		mgmtToken = "mmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmm"
	)

	setupKitHTTP := func(t *testing.T, slotVariantsVersion string, onAction func(req Action, jobID string, w http.ResponseWriter), onEvents func(jobID string, w http.ResponseWriter)) (*fakeTool, *atomic.Int32) {
		t.Helper()
		fake := newFakeTool(t)
		pkgDir := filepath.Join(fake.tool.ModuleDirectory, "localmodels")
		if err := os.MkdirAll(pkgDir, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"model_server.py", "model_management.py", "library_switch.py"} {
			if err := os.WriteFile(filepath.Join(pkgDir, name), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		manifest := fmt.Sprintf(`{"schemaVersion":1,"version":"0.2.10rc2","capabilities":{"slotVariants":%q,"engineUpgrade":"1.0","library":"2.1"},"assets":{"localmodels/library_switch.py":"sha256:abc"}}`, slotVariantsVersion)
		if err := os.WriteFile(filepath.Join(fake.tool.ModuleDirectory, "tool.json"), []byte(manifest), 0o600); err != nil {
			t.Fatal(err)
		}

		oldRow := modelWithVariantUpdate(oldID, newID, "loaded", "optional", true, true)
		payload := status(oldRow)
		payload["slots"] = []any{
			map[string]any{
				"slot_id":         "qwen4-35b-a3b",
				"display_name":    "Qwen4 35B-A3B",
				"active_model_id": oldID,
				"catalog_status":  "deprecated",
				"variant_update":  oldRow["variant_update"],
			},
		}
		fake.write("status.json", payload)

		var actionPosts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/v1/library/status":
				data, err := os.ReadFile(filepath.Join(fake.state, "status.json"))
				if err != nil {
					http.NotFound(w, r)
					return
				}
				_, _ = w.Write(data)
			case r.Method == http.MethodPost && r.URL.Path == libraryActions:
				actionPosts.Add(1)
				if r.Header.Get("Authorization") != "Bearer "+mgmtToken {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				var req Action
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				jobID := r.Header.Get("X-LocalModels-Request")
				onAction(req, jobID, w)
			case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/jobs/") && strings.HasSuffix(r.URL.Path, "/events"):
				jobID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/jobs/"), "/events")
				onEvents(jobID, w)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		fake.write("handshake.json", map[string]any{
			"schema":           "localmodels.model-server/v1",
			"token":            readToken,
			"management_token": mgmtToken,
			"private_status":   true,
			"capacity":         true,
			"port":             srv.Listener.Addr().(*net.TCPAddr).Port,
		})
		return fake, &actionPosts
	}

	t.Run("kit_http_1_0_refuses_without_posting", func(t *testing.T) {
		fake, actionPosts := setupKitHTTP(t, "1.0",
			func(_ Action, _ string, w http.ResponseWriter) { w.WriteHeader(http.StatusBadRequest) },
			func(_ string, w http.ResponseWriter) { w.WriteHeader(http.StatusNotFound) },
		)
		if fake.tool.SupportsSlotVariants() {
			t.Fatal("expected SupportsSlotVariants() == false for Kit HTTP 1.0 even with library_switch.py on disk")
		}

		lib := newLibrary(t, fake, &recorder{}, 10*time.Millisecond)
		snap := lib.Refresh(context.Background())
		if !snap.Available || len(snap.Slots) == 0 {
			t.Fatalf("expected available snapshot with slot metadata, got available=%v slots=%d", snap.Available, len(snap.Slots))
		}

		for _, action := range []Action{
			{Name: ActionUpgradeVariant, Model: oldID},
			{Name: ActionPauseVariantUpgrade, Model: oldID},
			{Name: ActionCancelVariantUpgrade, Model: oldID},
		} {
			refusal, answered := lib.Act(context.Background(), action, soon())
			if !answered || refusal == nil || refusal.Code != CodeVariantUpgradeUnsupported {
				t.Fatalf("Act(%s) = (%+v, %v), want %s", action.Name, refusal, answered, CodeVariantUpgradeUnsupported)
			}
		}
		if got := actionPosts.Load(); got != 0 {
			t.Fatalf("Kit HTTP 1.0 must never POST %s, got %d posts", libraryActions, got)
		}
	})

	t.Run("kit_http_1_1_dispatches_upgrade_and_pause_keep_partial", func(t *testing.T) {
		var mu sync.Mutex
		jobs := make(map[string]Action)
		pauseRelease := make(chan struct{})
		var pauseReleaseOnce sync.Once
		releasePause := func() { pauseReleaseOnce.Do(func() { close(pauseRelease) }) }
		t.Cleanup(releasePause)

		fake, actionPosts := setupKitHTTP(t, "1.1",
			func(req Action, jobID string, w http.ResponseWriter) {
				mu.Lock()
				jobs[jobID] = req
				mu.Unlock()
				w.WriteHeader(http.StatusAccepted)
				_, _ = fmt.Fprintf(w, `{"job_id":%q}`, jobID)
			},
			func(jobID string, w http.ResponseWriter) {
				mu.Lock()
				req := jobs[jobID]
				mu.Unlock()
				w.WriteHeader(http.StatusOK)
				flusher, _ := w.(http.Flusher)
				switch req.Name {
				case ActionUpgradeVariant:
					_, _ = fmt.Fprintf(w, "{\"data\":{\"type\":\"phase\",\"phase\":\"download\",\"from_model\":%q,\"to_model\":%q}}\n", oldID, newID)
					_, _ = fmt.Fprintln(w, `{"data":{"type":"progress","phase":"download","done_bytes":4200000000,"total_bytes":14000000000,"percent":30,"bytes_per_sec":40000000}}`)
					if flusher != nil {
						flusher.Flush()
					}
					<-pauseRelease
					_, _ = fmt.Fprintln(w, `{"data":{"type":"error","ok":false,"code":"CANCELLED","message":"paused","rolled_back":false,"old_intact":true}}`)
					_, _ = fmt.Fprintln(w, `{"exit_code":130}`)
				case ActionCancel:
					_, _ = fmt.Fprintln(w, `{"data":{"schema":"localmodels.library-event/v1","event":"result","ok":true}}`)
					_, _ = fmt.Fprintln(w, `{"exit_code":0}`)
				default:
					_, _ = fmt.Fprintln(w, `{"exit_code":1}`)
				}
			},
		)
		if !fake.tool.SupportsSlotVariants() {
			t.Fatal("expected SupportsSlotVariants() == true for Kit HTTP 1.1")
		}

		record := &recorder{}
		lib := newLibrary(t, fake, record, 10*time.Millisecond)
		lib.Refresh(context.Background())

		refusal, answered := lib.Act(context.Background(), Action{Name: ActionUpgradeVariant, Model: oldID}, soon())
		if !answered || refusal != nil {
			t.Fatalf("Act(upgrade_variant) = (%+v, %v), want accepted", refusal, answered)
		}
		waitFor(t, "Kit HTTP 1.1 download progress observed", func() bool {
			row := modelState(record.last(), oldID)
			return row != nil && row.VariantUpdate != nil && row.VariantUpdate.Progress != nil && row.VariantUpdate.Progress.DoneBytes == 4200000000
		})

		refusal, answered = lib.Act(context.Background(), Action{Name: ActionPauseVariantUpgrade, Model: oldID}, soon())
		if !answered || refusal != nil {
			t.Fatalf("Act(pause_variant_upgrade) = (%+v, %v), want accepted", refusal, answered)
		}
		releasePause()
		waitFor(t, "Kit HTTP 1.1 paused state observed", func() bool {
			row := modelState(record.last(), oldID)
			return row != nil && row.VariantUpdate != nil && row.VariantUpdate.UpgradeState == variantUpgradeStatePaused
		})

		if got := actionPosts.Load(); got != 2 {
			t.Fatalf("expected 2 POST %s calls (upgrade_variant + cancel keep_partial), got %d", libraryActions, got)
		}
		mu.Lock()
		defer mu.Unlock()
		var sawUpgrade, sawPauseCancel bool
		for _, req := range jobs {
			if req.Name == ActionUpgradeVariant && req.Model == oldID && req.TargetModel == newID && req.StageOnly && !req.ApplyStaged && !req.ReplaceFirst {
				sawUpgrade = true
			}
			if req.Name == ActionCancel && req.Model == newID && req.KeepPartial {
				sawPauseCancel = true
			}
		}
		if !sawUpgrade || !sawPauseCancel {
			t.Fatalf("expected upgrade_variant and cancel(keep_partial=true) HTTP payloads, got %+v", jobs)
		}
	})
}

func TestVariantUpgradeErrorMessageClipsTo500Runes(t *testing.T) {
	fake := newFakeTool(t)
	writeSlotVariantsCapableKit(t, fake)

	oldID := "qwen4-35b-a3b:q4_k_m"
	newID := "qwen4-35b-a3b:gsq-iq3s"
	oldRow := modelWithVariantUpdate(oldID, newID, "loaded", "optional", true, true)
	fake.write("status.json", status(oldRow))

	longMsg := strings.Repeat("x", 600)
	fake.script("switch-stage", fakeScript{
		Lines: []fakeLine{
			{Line: json.RawMessage(`{"type":"phase","phase":"download","from_model":"` + oldID + `","to_model":"` + newID + `"}`)},
			{Line: json.RawMessage(`{"type":"error","ok":false,"code":"DOWNLOAD_FAILED","message":"` + longMsg + `","rolled_back":false,"old_intact":true}`)},
		},
		Exit: 1,
	})

	record := &recorder{}
	lib := newLibrary(t, fake, record, 10*time.Millisecond)
	lib.Refresh(context.Background())

	refusal, answered := lib.Act(context.Background(), Action{Name: ActionUpgradeVariant, Model: oldID}, soon())
	if !answered || refusal != nil {
		t.Fatalf("Act(upgrade_variant) = (%+v, %v), want accepted", refusal, answered)
	}
	waitFor(t, "failed variant upgrade overlay with clipped error_message", func() bool {
		row := modelState(record.last(), oldID)
		return row != nil && row.VariantUpdate != nil && row.VariantUpdate.UpgradeState == variantUpgradeStateFailed
	})
	row := modelState(record.last(), oldID)
	if gotLen := utf8.RuneCountInString(row.VariantUpdate.ErrorMessage); gotLen == 0 || gotLen > 500 {
		t.Fatalf("variant_update.error_message rune count = %d, want 1..500", gotLen)
	}
}

func TestVariantUpgradeSpaceSaverStreamsProgressAndAllowsPauseCancel(t *testing.T) {
	fake := newFakeTool(t)
	writeSlotVariantsCapableKit(t, fake)

	oldID := "qwen4-35b-a3b:q4_k_m"
	newID := "qwen4-35b-a3b:gsq-iq3s"
	oldRow := modelWithVariantUpdate(oldID, newID, "idle", "optional", false, true)
	fake.write("status.json", status(oldRow))

	gate := filepath.Join(fake.state, "gate-space-saver")
	if err := os.WriteFile(gate, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	fake.script("switch-space-saver", fakeScript{
		Lines: []fakeLine{
			{Line: json.RawMessage(`{"type":"phase","phase":"reclaim","from_model":"` + oldID + `","to_model":"` + newID + `"}`)},
			{Line: json.RawMessage(`{"type":"phase","phase":"download","from_model":"` + oldID + `","to_model":"` + newID + `"}`)},
			{Line: json.RawMessage(`{"type":"progress","phase":"download","done_bytes":3500000000,"total_bytes":14000000000,"percent":25,"bytes_per_sec":42000000}`)},
			{WaitFile: "gate-space-saver", Line: json.RawMessage(`{"type":"error","ok":false,"code":"CANCELLED","message":"paused","rolled_back":false,"old_intact":false}`)},
		},
		Exit: 130,
	})
	fake.script("cancel-keep-partial", fakeScript{
		Lines: []fakeLine{{Line: json.RawMessage(`{"schema":"localmodels.library-event/v1","event":"result","ok":true}`)}},
	})
	fake.script("cancel", fakeScript{
		Lines: []fakeLine{{Line: json.RawMessage(`{"schema":"localmodels.library-event/v1","event":"result","ok":true}`)}},
	})

	record := &recorder{}
	lib := newLibrary(t, fake, record, 10*time.Millisecond)
	lib.Refresh(context.Background())

	refusal, answered := lib.Act(context.Background(), Action{Name: ActionUpgradeVariant, Model: oldID, ReplaceFirst: true}, soon())
	if !answered || refusal != nil {
		t.Fatalf("Act(space-saver) = (%+v, %v), want accepted", refusal, answered)
	}

	// After reclaim -> download, progress MUST stream and SpaceSaverActive stays true!
	waitFor(t, "space-saver download progress delivered", func() bool {
		row := modelState(record.last(), oldID)
		return row != nil && row.VariantUpdate != nil &&
			row.VariantUpdate.UpgradeState == variantUpgradeStateDownloading &&
			row.VariantUpdate.SpaceSaverActive != nil && *row.VariantUpdate.SpaceSaverActive &&
			row.VariantUpdate.Progress != nil && row.VariantUpdate.Progress.DoneBytes == 3500000000
	})

	// Unload/Remove must be refused with JOB_RUNNING while space-saver download runs (P2-6).
	refusal, answered = lib.Act(context.Background(), Action{Name: ActionUnload, Model: oldID}, soon())
	if !answered || refusal == nil || refusal.Code != "JOB_RUNNING" {
		t.Fatalf("Act(unload) during variant upgrade = (%+v, %v), want JOB_RUNNING", refusal, answered)
	}
	refusal, answered = lib.Act(context.Background(), Action{Name: ActionRemove, Model: oldID}, soon())
	if !answered || refusal == nil || refusal.Code != "JOB_RUNNING" {
		t.Fatalf("Act(remove) during variant upgrade = (%+v, %v), want JOB_RUNNING", refusal, answered)
	}

	// Pause must succeed cleanly during space-saver download phase!
	refusal, answered = lib.Act(context.Background(), Action{Name: ActionPauseVariantUpgrade, Model: oldID}, soon())
	if !answered || refusal != nil {
		t.Fatalf("Act(pause_variant_upgrade) during space-saver = (%+v, %v), want accepted", refusal, answered)
	}
	_ = os.Remove(gate)
	waitFor(t, "space-saver paused cleanly", func() bool {
		row := modelState(record.last(), oldID)
		return row != nil && row.VariantUpdate != nil && row.VariantUpdate.UpgradeState == variantUpgradeStatePaused
	})

	// Cancel must succeed cleanly after pause.
	refusal, answered = lib.Act(context.Background(), Action{Name: ActionCancelVariantUpgrade, Model: oldID}, soon())
	if !answered || refusal != nil {
		t.Fatalf("Act(cancel_variant_upgrade) = (%+v, %v), want accepted", refusal, answered)
	}
}

func TestEnsureLoadedWaitsForVariantSwitchAndFollowsTarget(t *testing.T) {
	fake := newFakeTool(t)
	writeSlotVariantsCapableKit(t, fake)

	oldID := "qwen4-35b-a3b:q4_k_m"
	newID := "qwen4-35b-a3b:gsq-iq3s"
	slotPi := SlotPiModelID("qwen4-35b-a3b")

	oldRow := modelWithVariantUpdate(oldID, newID, "loaded", "optional", true, true)
	oldRow["variant_update"].(map[string]any)["staged_ready"] = true
	fake.write("status.json", status(oldRow))

	afterRow := model(newID, "loaded")
	afterRow["slot_id"] = "qwen4-35b-a3b"
	afterRow["display_name"] = "Qwen4 35B-A3B"
	afterRow["catalog_status"] = "active"
	afterRow["pi_model"] = "localmodels-lib-qwen4-new/Qwen4-New"
	afterStatus, _ := json.Marshal(status(afterRow))

	switchGate := filepath.Join(fake.state, "gate-switch-apply")
	if err := os.WriteFile(switchGate, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	fake.script("switch-apply", fakeScript{
		Lines: []fakeLine{
			{Line: json.RawMessage(`{"type":"phase","phase":"switch","from_model":"` + oldID + `","to_model":"` + newID + `"}`)},
			{WaitFile: "gate-switch-apply", Line: json.RawMessage(`{"type":"phase","phase":"cleanup","from_model":"` + oldID + `","to_model":"` + newID + `"}`)},
			{Line: json.RawMessage(`{"type":"result","ok":true,"from_model":"` + oldID + `","to_model":"` + newID + `","staged":true,"switched":true,"removed_old":true}`)},
		},
		StatusAfter: afterStatus,
	})

	var teardownCalls atomic.Int32
	record := &recorder{}
	lib := New(Options{
		Tool:                &fake.tool,
		Environment:         map[string]string{"LOCALMODELS_FAKE_TOOL": "1", "PATH": os.Getenv("PATH")},
		JobDirectory:        t.TempDir(),
		Publish:             record.publish,
		ProgressInterval:    10 * time.Millisecond,
		ActionTimeout:       5 * time.Second,
		StatusTimeout:       5 * time.Second,
		EnsureLoadTimeout:   5 * time.Second,
		BeforeModelTeardown: func() { teardownCalls.Add(1) },
	})
	t.Cleanup(lib.Close)
	lib.Refresh(context.Background())

	// Direct apply-staged publishes switching immediately & invokes BeforeModelTeardown (P2-5).
	refusal, answered := lib.Act(context.Background(), Action{Name: ActionUpgradeVariant, Model: oldID}, soon())
	if !answered || refusal != nil {
		t.Fatalf("Act(upgrade_variant staged) = (%+v, %v), want accepted", refusal, answered)
	}
	waitFor(t, "switching overlay published immediately", func() bool {
		row := modelState(record.last(), oldID)
		return row != nil && row.VariantUpdate != nil && row.VariantUpdate.UpgradeState == variantUpgradeStateSwitching
	})
	if teardownCalls.Load() == 0 {
		t.Fatal("expected BeforeModelTeardown to be called for direct --apply-staged")
	}

	// While switching, EnsureLoaded(slotPi) MUST block and wait (not take fast-path or fail),
	// then follow newID and return nil once newID replaces oldID as loaded (P1-2).
	waiting := make(chan struct{}, 1)
	lib.testWaiting = func(string) {
		select {
		case waiting <- struct{}{}:
		default:
		}
	}
	ensureDone := make(chan error, 1)
	go func() {
		ensureDone <- lib.EnsureLoaded(context.Background(), slotPi)
	}()

	select {
	case <-waiting:
	case <-time.After(3 * time.Second):
		t.Fatal("EnsureLoaded did not enter waitLoaded while variant switch was active")
	}
	select {
	case err := <-ensureDone:
		t.Fatalf("EnsureLoaded returned prematurely while switch still blocked: %v", err)
	default:
	}

	_ = os.Remove(switchGate)
	select {
	case err := <-ensureDone:
		if err != nil {
			t.Fatalf("EnsureLoaded returned error after variant switch completed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("EnsureLoaded timed out waiting for variant switch to finish")
	}
}

func TestPhaseStartedPreservesSlotIdentityAndVariantOverlay(t *testing.T) {
	fake := newFakeTool(t)
	writeSlotVariantsCapableKit(t, fake)

	oldID := "qwen4-35b-a3b:q4_k_m"
	newID := "qwen4-35b-a3b:gsq-iq3s"
	otherID := "gemma3-4b:q4_k_m"
	slotPi := SlotPiModelID("qwen4-35b-a3b")

	oldRow := modelWithVariantUpdate(oldID, newID, "loaded", "optional", true, true)
	otherRow := model(otherID, "absent")
	fake.write("status.json", status(oldRow, otherRow))

	stageGate := filepath.Join(fake.state, "gate-stage-phase")
	otherGate := filepath.Join(fake.state, "gate-other-dl")
	for _, p := range []string{stageGate, otherGate} {
		if err := os.WriteFile(p, []byte("1"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	defer func() {
		_ = os.Remove(stageGate)
		_ = os.Remove(otherGate)
	}()

	fake.script("switch-stage", fakeScript{
		Lines: []fakeLine{
			{Line: json.RawMessage(`{"type":"phase","phase":"download","from_model":"` + oldID + `","to_model":"` + newID + `"}`)},
			{Line: json.RawMessage(`{"type":"progress","phase":"download","done_bytes":2000000000,"total_bytes":14000000000,"percent":14}`)},
			{WaitFile: "gate-stage-phase", Line: json.RawMessage(`{"type":"error","ok":false,"code":"CANCELLED","message":"stopped"}`)},
		},
		Exit: 130,
	})
	fake.script("download", fakeScript{
		Lines: []fakeLine{
			{Line: json.RawMessage(`{"schema":"localmodels.library-event/v1","event":"progress","model":"` + otherID + `","phase":"download","done":100,"total":1000}`)},
			{WaitFile: "gate-other-dl", Line: json.RawMessage(`{"schema":"localmodels.library-event/v1","event":"result","ok":true}`)},
		},
	})

	record := &recorder{}
	lib := newLibrary(t, fake, record, 10*time.Millisecond)
	lib.Refresh(context.Background())

	if refusal, answered := lib.Act(context.Background(), Action{Name: ActionUpgradeVariant, Model: oldID}, soon()); !answered || refusal != nil {
		t.Fatalf("Act(upgrade_variant) = (%+v, %v)", refusal, answered)
	}
	waitFor(t, "variant download active", func() bool {
		row := modelState(record.last(), oldID)
		return row != nil && row.VariantUpdate != nil && row.VariantUpdate.UpgradeState == variantUpgradeStateDownloading
	})

	// Trigger phaseStarted on an unrelated model; slot identity & variant overlay MUST survive!
	if refusal, answered := lib.Act(context.Background(), Action{Name: ActionDownload, Model: otherID}, soon()); !answered || refusal != nil {
		t.Fatalf("Act(download other) = (%+v, %v)", refusal, answered)
	}
	waitFor(t, "unrelated model download progress observed while slot overlay stays intact", func() bool {
		snap := record.last()
		other := modelState(snap, otherID)
		old := modelState(snap, oldID)
		return other != nil && other.State == "downloading" &&
			old != nil && old.SlotPiModel == slotPi &&
			old.VariantUpdate != nil && old.VariantUpdate.UpgradeState == variantUpgradeStateDownloading
	})
	_ = os.Remove(otherGate)
	_ = os.Remove(stageGate)
}

func TestIdleSweeperSkipsActiveAndPendingVariantUpgrade(t *testing.T) {
	fake := newFakeTool(t)
	writeSlotVariantsCapableKit(t, fake)

	oldID := "qwen4-35b-a3b:q4_k_m"
	newID := "qwen4-35b-a3b:gsq-iq3s"
	oldRow := modelWithVariantUpdate(oldID, newID, "loaded", "optional", true, true)
	fake.write("status.json", status(oldRow))

	baseNow := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	var currentNow atomic.Int64
	currentNow.Store(baseNow.UnixNano())

	lib := New(Options{
		Tool:              &fake.tool,
		Environment:       map[string]string{"LOCALMODELS_FAKE_TOOL": "1", "PATH": os.Getenv("PATH")},
		JobDirectory:      t.TempDir(),
		IdleUnloadTTL:     1 * time.Minute,
		IdleSweepInterval: time.Hour,
		Now:               func() time.Time { return time.Unix(0, currentNow.Load()).UTC() },
	})
	t.Cleanup(lib.Close)
	lib.Refresh(context.Background())

	// Advance clock well past IdleUnloadTTL.
	currentNow.Store(baseNow.Add(10 * time.Minute).UnixNano())

	// Active variant upgrade overlay must prevent idle sweep.
	lib.mu.Lock()
	lib.variantUpgrades[oldID] = &variantUpgradeOverlay{id: 1, targetModelID: newID, state: variantUpgradeStateDownloading}
	lib.mu.Unlock()
	lib.sweepIdleModels()
	for _, call := range recordedCalls(fake) {
		if strings.Contains(call, "unload") {
			t.Fatalf("idle sweeper must not unload model with active variant upgrade, calls=%v", recordedCalls(fake))
		}
	}

	// Pending variant swap must also prevent idle sweep.
	lib.mu.Lock()
	delete(lib.variantUpgrades, oldID)
	lib.pendingVariantSwaps[oldID] = pendingVariantSwap{action: Action{Name: ActionUpgradeVariant, Model: oldID, TargetModel: newID, ApplyStaged: true}}
	lib.mu.Unlock()
	lib.sweepIdleModels()
	for _, call := range recordedCalls(fake) {
		if strings.Contains(call, "unload") {
			t.Fatalf("idle sweeper must not unload model with pending variant swap, calls=%v", recordedCalls(fake))
		}
	}
}

func TestPauseVariantUpgradeRefusesWhenTransitionedToSwitchingMidCancel(t *testing.T) {
	fake := newFakeTool(t)
	writeSlotVariantsCapableKit(t, fake)

	oldID := "qwen4-35b-a3b:q4_k_m"
	newID := "qwen4-35b-a3b:gsq-iq3s"
	oldRow := modelWithVariantUpdate(oldID, newID, "loaded", "optional", true, true)
	fake.write("status.json", status(oldRow))

	cancelGate := filepath.Join(fake.state, "gate-cancel-race")
	if err := os.WriteFile(cancelGate, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	fake.script("cancel-keep-partial", fakeScript{
		Lines: []fakeLine{
			{WaitFile: "gate-cancel-race", Line: json.RawMessage(`{"schema":"localmodels.library-event/v1","event":"result","ok":true}`)},
		},
	})

	lib := newLibrary(t, fake, &recorder{}, 10*time.Millisecond)
	lib.Refresh(context.Background())

	overlay := &variantUpgradeOverlay{
		id:            42,
		targetModelID: newID,
		state:         variantUpgradeStateDownloading,
	}
	lib.mu.Lock()
	lib.variantUpgrades[oldID] = overlay
	lib.mu.Unlock()

	type pauseRes struct {
		code string
	}
	done := make(chan pauseRes, 1)
	go func() {
		ref, _ := lib.Act(context.Background(), Action{Name: ActionPauseVariantUpgrade, Model: oldID}, soon())
		code := ""
		if ref != nil {
			code = ref.Code
		}
		done <- pauseRes{code: code}
	}()

	// Wait until pauseVariantUpgrade has set overlay.pausing=true and released l.mu to run cancel.
	waitFor(t, "pauseVariantUpgrade sets pausing flag", func() bool {
		lib.mu.Lock()
		defer lib.mu.Unlock()
		return overlay.pausing
	})

	// Simulate concurrent transition into switching before cancel returns.
	lib.mu.Lock()
	overlay.switching = true
	overlay.state = variantUpgradeStateSwitching
	lib.mu.Unlock()
	_ = os.Remove(cancelGate)

	res := <-done
	if res.code != "INVALID_STATE" {
		t.Fatalf("pauseVariantUpgrade after switching race returned code %q, want INVALID_STATE", res.code)
	}
	lib.mu.Lock()
	notice := lib.variantUpgradeNotices[oldID]
	stillPausing := overlay.pausing
	lib.mu.Unlock()
	if notice != nil || stillPausing {
		t.Fatalf("pauseVariantUpgrade must not write paused notice or leave pausing=true: notice=%+v pausing=%v", notice, stillPausing)
	}
}

func TestCancelVariantUpgradeKeepsOverlayAndReturnsErrorWhenCancelFailsWhileRunning(t *testing.T) {
	fake := newFakeTool(t)
	writeSlotVariantsCapableKit(t, fake)

	oldID := "qwen4-35b-a3b:q4_k_m"
	newID := "qwen4-35b-a3b:gsq-iq3s"
	oldRow := modelWithVariantUpdate(oldID, newID, "loaded", "optional", true, true)
	fake.write("status.json", status(oldRow))

	stageGate := filepath.Join(fake.state, "gate-cancel-fail-stage")
	if err := os.WriteFile(stageGate, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Remove(stageGate) }()

	afterRow := model(newID, "loaded")
	afterRow["slot_id"] = "qwen4-35b-a3b"
	afterRow["display_name"] = "Qwen4 35B-A3B"
	afterRow["catalog_status"] = "active"
	afterRow["pi_model"] = "localmodels-lib-qwen4-new/Qwen4-New"
	afterStatus, _ := json.Marshal(status(afterRow))

	fake.script("switch-stage", fakeScript{
		Lines: []fakeLine{
			{Line: json.RawMessage(`{"type":"phase","phase":"download","from_model":"` + oldID + `","to_model":"` + newID + `"}`)},
			{Line: json.RawMessage(`{"type":"progress","phase":"download","done_bytes":5000000000,"total_bytes":14000000000,"percent":35,"bytes_per_sec":40000000}`)},
			{WaitFile: "gate-cancel-fail-stage", Line: json.RawMessage(`{"type":"result","ok":true,"from_model":"` + oldID + `","to_model":"` + newID + `","staged":true,"switched":false}`)},
		},
	})
	fake.script("switch-apply", fakeScript{
		Lines: []fakeLine{
			{Line: json.RawMessage(`{"type":"phase","phase":"switch","from_model":"` + oldID + `","to_model":"` + newID + `"}`)},
			{Line: json.RawMessage(`{"type":"result","ok":true,"from_model":"` + oldID + `","to_model":"` + newID + `","staged":true,"switched":true,"removed_old":true}`)},
		},
		StatusAfter: afterStatus,
	})
	// Simulate cancel failing with non-zero exit while the switch subprocess is still running.
	fake.script("cancel", fakeScript{
		Lines: []fakeLine{{Line: json.RawMessage(`"cancel timed out"`)}},
		Exit:  1,
	})
	fake.script("cancel-keep-partial", fakeScript{
		Lines: []fakeLine{{Line: json.RawMessage(`"pause failed"`)}},
		Exit:  1,
	})

	record := &recorder{}
	lib := newLibrary(t, fake, record, 10*time.Millisecond)
	lib.Refresh(context.Background())

	if refusal, answered := lib.Act(context.Background(), Action{Name: ActionUpgradeVariant, Model: oldID}, soon()); !answered || refusal != nil {
		t.Fatalf("Act(upgrade_variant) = (%+v, %v), want accepted", refusal, answered)
	}
	waitFor(t, "variant download progress active", func() bool {
		row := modelState(record.last(), oldID)
		return row != nil && row.VariantUpdate != nil &&
			row.VariantUpdate.UpgradeState == variantUpgradeStateDownloading &&
			row.VariantUpdate.Progress != nil && row.VariantUpdate.Progress.DoneBytes == 5000000000
	})

	// Cancel fails: MUST return a refusal and keep the overlay intact (not falsely cleared).
	refusal, answered := lib.Act(context.Background(), Action{Name: ActionCancelVariantUpgrade, Model: oldID}, soon())
	if !answered || refusal == nil || refusal.Code != CodeToolFailed {
		t.Fatalf("Act(cancel_variant_upgrade) on tool failure = (%+v, %v), want TOOL_FAILED", refusal, answered)
	}
	lib.mu.Lock()
	ov := lib.variantUpgrades[oldID]
	stillActive := ov != nil && !ov.cancelling && ov.state == variantUpgradeStateDownloading
	lib.mu.Unlock()
	if !stillActive {
		t.Fatalf("overlay must remain active and unfenced after failed cancel: %+v", ov)
	}
	row := modelState(record.last(), oldID)
	if row == nil || row.VariantUpdate == nil || row.VariantUpdate.UpgradeState != variantUpgradeStateDownloading {
		t.Fatalf("snapshot must still show downloading overlay after failed cancel: %+v", row)
	}

	// Pause with non-JSON non-zero exit must also fail closed and keep downloading overlay.
	refusal, answered = lib.Act(context.Background(), Action{Name: ActionPauseVariantUpgrade, Model: oldID}, soon())
	if !answered || refusal == nil || refusal.Code != CodeToolFailed {
		t.Fatalf("Act(pause_variant_upgrade) on non-JSON failure = (%+v, %v), want TOOL_FAILED", refusal, answered)
	}
	lib.mu.Lock()
	ov = lib.variantUpgrades[oldID]
	stillDownloading := ov != nil && !ov.pausing && ov.state == variantUpgradeStateDownloading
	lib.mu.Unlock()
	if !stillDownloading {
		t.Fatalf("overlay must remain downloading after failed pause: %+v", ov)
	}

	// Let the uncancelled upgrade finish cleanly.
	_ = os.Remove(stageGate)
	waitFor(t, "uncancelled upgrade completes after failed cancel", func() bool {
		return modelState(record.last(), newID) != nil
	})
}

func TestCancelVariantUpgradeFencesSupervisorAgainstSilentCompletion(t *testing.T) {
	fake := newFakeTool(t)
	writeSlotVariantsCapableKit(t, fake)

	oldID := "qwen4-35b-a3b:q4_k_m"
	newID := "qwen4-35b-a3b:gsq-iq3s"
	oldRow := modelWithVariantUpdate(oldID, newID, "loaded", "optional", true, true)
	fake.write("status.json", status(oldRow))

	stageGate := filepath.Join(fake.state, "gate-cancel-fence")
	if err := os.WriteFile(stageGate, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Remove(stageGate) }()

	// Even if switch-stage finishes with ok:true right after cancel succeeds,
	// the fenced supervisor must NOT proceed to --apply-staged or pendingVariantSwaps.
	fake.script("switch-stage", fakeScript{
		Lines: []fakeLine{
			{Line: json.RawMessage(`{"type":"phase","phase":"download","from_model":"` + oldID + `","to_model":"` + newID + `"}`)},
			{Line: json.RawMessage(`{"type":"progress","phase":"download","done_bytes":8000000000,"total_bytes":14000000000,"percent":57,"bytes_per_sec":40000000}`)},
			{WaitFile: "gate-cancel-fence", Line: json.RawMessage(`{"type":"result","ok":true,"from_model":"` + oldID + `","to_model":"` + newID + `","staged":true,"switched":false}`)},
		},
	})
	fake.script("cancel", fakeScript{
		Lines: []fakeLine{
			{Line: json.RawMessage(`{"schema":"localmodels.library-event/v1","event":"result","ok":true}`)},
		},
	})

	record := &recorder{}
	lib := newLibrary(t, fake, record, 10*time.Millisecond)
	lib.Refresh(context.Background())

	if refusal, answered := lib.Act(context.Background(), Action{Name: ActionUpgradeVariant, Model: oldID}, soon()); !answered || refusal != nil {
		t.Fatalf("Act(upgrade_variant) = (%+v, %v), want accepted", refusal, answered)
	}
	waitFor(t, "variant download active before cancel", func() bool {
		row := modelState(record.last(), oldID)
		return row != nil && row.VariantUpdate != nil && row.VariantUpdate.UpgradeState == variantUpgradeStateDownloading
	})

	// Cancel succeeds: overlay stays fenced in l.variantUpgrades until supervisor exits.
	refusal, answered := lib.Act(context.Background(), Action{Name: ActionCancelVariantUpgrade, Model: oldID}, soon())
	if !answered || refusal != nil {
		t.Fatalf("Act(cancel_variant_upgrade) = (%+v, %v), want accepted", refusal, answered)
	}
	lib.mu.Lock()
	fencedOverlay := lib.variantUpgrades[oldID]
	isFenced := fencedOverlay != nil && fencedOverlay.cancelling
	lib.mu.Unlock()
	if !isFenced {
		t.Fatalf("expected fenced cancelling overlay until supervisor exits, got %+v", fencedOverlay)
	}

	// Release switch-stage so it exits 0 with ok:true; supervisor must honor cancellation
	// and never call --apply-staged or queue pendingVariantSwaps.
	_ = os.Remove(stageGate)
	waitFor(t, "fenced supervisor exits and cleans up overlay", func() bool {
		lib.mu.Lock()
		defer lib.mu.Unlock()
		return lib.variantUpgrades[oldID] == nil && len(lib.pendingVariantSwaps) == 0
	})

	for _, call := range recordedCalls(fake) {
		if strings.Contains(call, "--apply-staged") {
			t.Fatalf("fenced supervisor must never invoke --apply-staged after confirmed cancel, calls=%v", recordedCalls(fake))
		}
	}
	row := modelState(record.last(), oldID)
	if row == nil || row.State != "loaded" || (row.VariantUpdate != nil && row.VariantUpdate.UpgradeState != "") {
		t.Fatalf("expected old model loaded with cleared upgrade_state after cancel, got %+v", row)
	}
}

func TestEnsureChatBindingResolvesSlotAndLegacySelectorsAcrossKitRestart(t *testing.T) {
	const (
		slotID       = "qwen4-35b-a3b"
		modelID      = "qwen4-35b-a3b:gsq-iq3s"
		activePi     = "localmodels-lib-qwen4-35b-gsq/Qwen4-35B-GSQ"
		legacyPi     = "localmodels-lib-qwen4-35b-q4/Qwen4-35B-Q4"
		firstLoadID  = "11111111111111111111111111111111"
		secondLoadID = "22222222222222222222222222222222"
		readToken    = "rrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrrr"
		mgmtToken    = "mmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmm"
	)
	slotPi := SlotPiModelID(slotID)

	fake := newFakeTool(t)
	pkgDir := filepath.Join(fake.tool.ModuleDirectory, "localmodels")
	if err := os.MkdirAll(pkgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "model_server.py"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	writeSlotAliases(fake.tool.StateDirectory, map[string][]string{
		slotID: {legacyPi, activePi},
	})

	keyFile := filepath.Join(fake.tool.StateDirectory, "api.key")
	if err := os.WriteFile(keyFile, []byte("secret-key"), 0o600); err != nil {
		t.Fatal(err)
	}

	var currentInstance atomic.Value
	currentInstance.Store(firstLoadID)
	var statusHits atomic.Int32
	var runtimeHits atomic.Int32

	makeModelRuntime := func(instanceID string) map[string]any {
		return map[string]any{
			"schema":      "localmodels.model-runtime/v1",
			"model_id":    modelID,
			"instance_id": instanceID,
			"revision":    instanceID[:16],
			"state":       "loaded",
			"resources": map[string]any{
				"effective_context_window": 131072,
				"degraded":                 false,
			},
			"inference": map[string]any{
				"protocol":          "openai-chat",
				"json_schema":       "supported_streaming",
				"vision":            false,
				"reasoning_efforts": []string{},
			},
			"optimizations": map[string]any{
				"conversation_cache": false,
				"room_warmup":        false,
				"prefix_warmup":      false,
				"prefill_progress":   false,
			},
		}
	}

	writeStatusForInstance := func(instanceID string) {
		row := model(modelID, "loaded")
		row["slot_id"] = slotID
		row["display_name"] = "Qwen4 35B-A3B"
		row["pi_model"] = activePi
		row["instance_id"] = instanceID
		row["endpoint"] = map[string]any{"base_url": "http://127.0.0.1:41000/v1", "model": "Qwen4-35B-GSQ"}
		row["pi_spec"] = map[string]any{
			"provider":       "localmodels-lib-qwen4-35b-gsq",
			"model":          "Qwen4-35B-GSQ",
			"pi_model":       activePi,
			"name":           "Qwen4 35B-A3B",
			"api":            "openai-completions",
			"base_url":       "http://127.0.0.1:41000/v1",
			"context_tokens": 131072,
			"efforts":        []string{},
			"api_key_file":   keyFile,
		}
		servingFixture(row)
		row["instance_id"] = instanceID
		row["model_runtime"] = makeModelRuntime(instanceID)
		fake.write("status.json", status(row))
		currentInstance.Store(instanceID)
	}
	writeStatusForInstance(firstLoadID)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/library/status":
			statusHits.Add(1)
			data, err := os.ReadFile(filepath.Join(fake.state, "status.json"))
			if err != nil {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(data)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/runtimes/"+modelID:
			runtimeHits.Add(1)
			inst := currentInstance.Load().(string)
			payload := map[string]any{
				"schema": "localmodels.runtimes/v1",
				"models": []any{makeModelRuntime(inst)},
			}
			_ = json.NewEncoder(w).Encode(payload)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	fake.write("handshake.json", map[string]any{
		"schema":           "localmodels.model-server/v1",
		"token":            readToken,
		"management_token": mgmtToken,
		"chat":             true,
		"capacity":         true,
		"port":             srv.Listener.Addr().(*net.TCPAddr).Port,
	})

	lib := newLibrary(t, fake, &recorder{}, 10*time.Millisecond)
	lib.SetSlotIdentityEnabled(true)
	if !lib.Refresh(context.Background()).Available {
		t.Fatal("initial Refresh failed")
	}

	// Both slot selector and legacy physical selector must pass IsLoadedHealthy
	// without falling back to engine /health when live instance matches.
	hitsBefore := statusHits.Load()
	for _, selector := range []string{slotPi, legacyPi} {
		if !lib.IsLoadedHealthy(context.Background(), selector) {
			t.Fatalf("IsLoadedHealthy(%q) = false on live Kit binding, want true", selector)
		}
	}
	if statusHits.Load() != hitsBefore || runtimeHits.Load() == 0 {
		t.Fatalf("expected direct /v1/runtimes check without extra status refresh: statusHits=%d->%d runtimeHits=%d", hitsBefore, statusHits.Load(), runtimeHits.Load())
	}

	// Simulate Kit model reload changing X-LocalModels-Instance on the same port.
	writeStatusForInstance(secondLoadID)
	statusBeforeReload := statusHits.Load()
	if !lib.IsLoadedHealthy(context.Background(), slotPi) {
		t.Fatal("IsLoadedHealthy(slotPi) = false after Kit instance reload, want rebind and true")
	}
	if statusHits.Load() <= statusBeforeReload {
		t.Fatal("expected IsLoadedHealthy(slotPi) to refresh and rebind after instance mismatch")
	}
	entry := readManagedPiModels(ManagedPiDir(fake.tool.StateDirectory))["localmodels-lib-qwen4-35b-gsq"]
	if entry.Headers[kitInstanceHeader] != secondLoadID {
		t.Fatalf("managed Pi profile header %s = %q, want rebound %q", kitInstanceHeader, entry.Headers[kitInstanceHeader], secondLoadID)
	}

	// Simulate another instance reload and verify EnsureLoaded via legacy physical selector rebinds cleanly.
	const thirdLoadID = "33333333333333333333333333333333"
	writeStatusForInstance(thirdLoadID)
	if err := lib.EnsureLoaded(context.Background(), legacyPi); err != nil {
		t.Fatalf("EnsureLoaded(legacyPi) failed after instance reload: %v", err)
	}
	entry = readManagedPiModels(ManagedPiDir(fake.tool.StateDirectory))["localmodels-lib-qwen4-35b-gsq"]
	if entry.Headers[kitInstanceHeader] != thirdLoadID {
		t.Fatalf("managed Pi profile header %s = %q, want rebound %q", kitInstanceHeader, entry.Headers[kitInstanceHeader], thirdLoadID)
	}
}

func TestPauseAndCancelVariantUpgradeRespectDeadlineClosedStoppingAndClose(t *testing.T) {
	oldID := "qwen4-35b-a3b:q4_k_m"
	newID := "qwen4-35b-a3b:gsq-iq3s"

	t.Run("stopping and closed reject pause and cancel immediately", func(t *testing.T) {
		fake := newFakeTool(t)
		writeSlotVariantsCapableKit(t, fake)
		fake.write("status.json", status(modelWithVariantUpdate(oldID, newID, "loaded", "optional", true, true)))

		lib := newLibrary(t, fake, &recorder{}, 10*time.Millisecond)
		lib.Refresh(context.Background())

		lib.mu.Lock()
		lib.variantUpgrades[oldID] = &variantUpgradeOverlay{id: 1, targetModelID: newID, state: variantUpgradeStateDownloading}
		lib.stoppingCount = 1
		lib.mu.Unlock()

		for _, name := range []string{ActionPauseVariantUpgrade, ActionCancelVariantUpgrade} {
			refusal, answered := lib.Act(context.Background(), Action{Name: name, Model: oldID}, soon())
			if !answered || refusal == nil || refusal.Detail != stoppingRefusal.Detail {
				t.Fatalf("Act(%s) while stopping = (%+v, %v), want stoppingRefusal", name, refusal, answered)
			}
		}

		lib.mu.Lock()
		lib.stoppingCount = 0
		lib.mu.Unlock()
		lib.Close()

		for _, name := range []string{ActionPauseVariantUpgrade, ActionCancelVariantUpgrade} {
			refusal, answered := lib.Act(context.Background(), Action{Name: name, Model: oldID}, soon())
			if !answered || refusal == nil || refusal.Detail != closedRefusal.Detail {
				t.Fatalf("Act(%s) after Close = (%+v, %v), want closedRefusal", name, refusal, answered)
			}
		}
	})

	for _, tc := range []struct {
		name   string
		action string
		script string
	}{
		{name: "pause_stalled_respects_deadline_and_close", action: ActionPauseVariantUpgrade, script: "cancel-keep-partial"},
		{name: "cancel_stalled_respects_deadline_and_close", action: ActionCancelVariantUpgrade, script: "cancel"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeTool(t)
			writeSlotVariantsCapableKit(t, fake)
			fake.write("status.json", status(modelWithVariantUpdate(oldID, newID, "loaded", "optional", true, true)))

			stallGate := filepath.Join(fake.state, "gate-stall-"+tc.action)
			if err := os.WriteFile(stallGate, []byte("1"), 0o600); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = os.Remove(stallGate) }()
			fake.script(tc.script, fakeScript{
				Lines: []fakeLine{
					{WaitFile: "gate-stall-" + tc.action, Line: json.RawMessage(`{"schema":"localmodels.library-event/v1","event":"result","ok":true}`)},
				},
			})

			lib := New(Options{
				Tool:             &fake.tool,
				Environment:      map[string]string{"LOCALMODELS_FAKE_TOOL": "1", "PATH": os.Getenv("PATH")},
				JobDirectory:     t.TempDir(),
				ProgressInterval: 10 * time.Millisecond,
				ActionTimeout:    3 * time.Second,
				StatusTimeout:    3 * time.Second,
			})
			lib.Refresh(context.Background())

			lib.mu.Lock()
			lib.variantUpgrades[oldID] = &variantUpgradeOverlay{id: 7, targetModelID: newID, state: variantUpgradeStateDownloading}
			lib.mu.Unlock()

			// Command expires in 80ms while cancel subprocess stays stalled.
			shortDeadline := time.Now().Add(80 * time.Millisecond)
			started := time.Now()
			refusal, answered := lib.Act(context.Background(), Action{Name: tc.action, Model: oldID}, shortDeadline)
			if answered || refusal != nil {
				t.Fatalf("stalled %s = (%+v, %v), want (nil, false) on deadline expiry", tc.action, refusal, answered)
			}
			if elapsed := time.Since(started); elapsed > 1*time.Second {
				t.Fatalf("stalled %s ignored deadline and blocked %v", tc.action, elapsed)
			}

			// Library.Close() must cancel l.ctx, terminate the tracked goroutine cleanly, and not hang.
			closeDone := make(chan struct{})
			go func() {
				lib.Close()
				close(closeDone)
			}()
			select {
			case <-closeDone:
			case <-time.After(5 * time.Second):
				t.Fatalf("Library.Close() hung waiting on stalled %s goroutine", tc.action)
			}
		})
	}
}

func TestSpaceSaverPauseClearsVariantSwitchTargets(t *testing.T) {
	fake := newFakeTool(t)
	writeSlotVariantsCapableKit(t, fake)

	oldID := "qwen4-35b-a3b:q4_k_m"
	newID := "qwen4-35b-a3b:gsq-iq3s"
	oldRow := modelWithVariantUpdate(oldID, newID, "idle", "optional", false, true)
	fake.write("status.json", status(oldRow))

	gate := filepath.Join(fake.state, "gate-space-saver-pause-target")
	if err := os.WriteFile(gate, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Remove(gate) }()
	fake.script("switch-space-saver", fakeScript{
		Lines: []fakeLine{
			{Line: json.RawMessage(`{"type":"phase","phase":"reclaim","from_model":"` + oldID + `","to_model":"` + newID + `"}`)},
			{Line: json.RawMessage(`{"type":"phase","phase":"download","from_model":"` + oldID + `","to_model":"` + newID + `"}`)},
			{Line: json.RawMessage(`{"type":"progress","phase":"download","done_bytes":2500000000,"total_bytes":14000000000,"percent":18,"bytes_per_sec":40000000}`)},
			{WaitFile: "gate-space-saver-pause-target", Line: json.RawMessage(`{"type":"error","ok":false,"code":"CANCELLED","message":"paused","rolled_back":false,"old_intact":false}`)},
		},
		Exit: 130,
	})
	fake.script("cancel-keep-partial", fakeScript{
		Lines: []fakeLine{{Line: json.RawMessage(`{"schema":"localmodels.library-event/v1","event":"result","ok":true}`)}},
	})

	record := &recorder{}
	lib := newLibrary(t, fake, record, 10*time.Millisecond)
	lib.Refresh(context.Background())

	if refusal, answered := lib.Act(context.Background(), Action{Name: ActionUpgradeVariant, Model: oldID, ReplaceFirst: true}, soon()); !answered || refusal != nil {
		t.Fatalf("Act(space-saver) = (%+v, %v), want accepted", refusal, answered)
	}
	waitFor(t, "space-saver entered download after reclaim", func() bool {
		row := modelState(record.last(), oldID)
		return row != nil && row.VariantUpdate != nil && row.VariantUpdate.UpgradeState == variantUpgradeStateDownloading
	})

	if refusal, answered := lib.Act(context.Background(), Action{Name: ActionPauseVariantUpgrade, Model: oldID}, soon()); !answered || refusal != nil {
		t.Fatalf("Act(pause_variant_upgrade) = (%+v, %v), want accepted", refusal, answered)
	}
	_ = os.Remove(gate)
	waitFor(t, "space-saver supervisor exits after pause", func() bool {
		lib.mu.Lock()
		defer lib.mu.Unlock()
		return lib.variantUpgrades[oldID] == nil
	})

	lib.mu.Lock()
	staleTarget := lib.variantSwitchTargets[oldID]
	lib.mu.Unlock()
	if staleTarget != "" {
		t.Fatalf("variantSwitchTargets[%q] = %q after Space-Saver pause, want cleared", oldID, staleTarget)
	}
	// Simulate old variant absent after reclaim (or cancelled from disk): ResolveActiveModelID
	// must NOT keep redirecting oldID to the uncompleted newID.
	absentRow := model(oldID, "absent")
	fake.write("status.json", status(absentRow))
	lib.Refresh(context.Background())
	if resolved := lib.ResolveActiveModelID(oldID); resolved != oldID {
		t.Fatalf("ResolveActiveModelID(%q) = %q after Space-Saver pause, want %q", oldID, resolved, oldID)
	}
}
