package localmodels

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	weightModelID  = "qwen4-35b-a3b:UD-Q4_K_XL"
	weightOtherID  = "qwen4-35b-a3b-q4-poly:UD-Q4_K_XL"
	weightRevision = "bac0ffea33d5d7167d6fb55e74bd742b099716fea92c67dd4f7828774288e1c3"
)

func weightStatus(t *testing.T, state string, fields map[string]any) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/library-status-dev38.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	row := doc["models"].([]any)[0].(map[string]any)
	doc["models"] = []any{row}
	row["id"], row["state"], row["pi_model"] = weightModelID, state, "localmodels-library/model"
	if fields != nil {
		update := map[string]any{
			"schema_version": 1, "available": true, "target_model_id": weightModelID, "target_revision": weightRevision,
			"download_bytes": 25096552544, "remaining_download_bytes": 25096552544, "reused_bytes": 11520258240 + 614194208,
			"coexist_disk_need_bytes": 25096552544, "disk_free_bytes": 60000000000, "disk_fits_coexist": true,
			"resumable_bytes": 0, "paused": false, "staged_ready": false, "in_progress": false, "blocked_reason": nil,
		}
		for key, value := range fields {
			update[key] = value
		}
		row["weight_update"] = update
	}
	data, err = json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestWeightUpdateOffer(t *testing.T) {
	for _, tt := range []struct {
		state  string
		fields map[string]any
		want   string
	}{
		{"idle", nil, ""},
		{"absent", map[string]any{}, ""},
		{"idle", map[string]any{"schema_version": 2}, ""},
		{"idle", map[string]any{"target_revision": strings.Repeat("B", 64)}, ""},
		{"loaded", map[string]any{"target_revision": strings.Repeat("1", 63)}, ""},
		{"idle", map[string]any{"resumable_bytes": 1}, ""},
		{"idle", map[string]any{"disk_fits_coexist": nil}, ""},
		{"idle", map[string]any{"reused_bytes": nil}, ""},
		{"idle", map[string]any{"target_model_id": "model:Q8"}, ""},
		{"idle", map[string]any{"target_revision": " "}, ""},
		{"idle", map[string]any{"available": false}, ""},
		{"idle", map[string]any{"staged_ready": true}, ""},
		{"idle", map[string]any{"remaining_download_bytes": nil}, ""},
		{"idle", map[string]any{"disk_free_bytes": 12}, "disk_insufficient"},
		{"idle", map[string]any{"disk_fits_coexist": false}, "disk_insufficient"},
		{"idle", map[string]any{"blocked_reason": "future_constraint"}, "blocked"},
		{"idle", map[string]any{}, "available"},
	} {
		snapshot, err := mapStatus(weightStatus(t, tt.state, tt.fields), time.Now())
		if err != nil || len(snapshot.Models) != 1 || snapshot.Models[0].ID != weightModelID {
			t.Fatalf("lost original row: %v %+v", err, snapshot)
		}
		row := snapshot.Models[0]
		got := ""
		if u := row.WeightUpdate; u != nil {
			got = u.State
			if u.TargetRevision != weightRevision || u.RemainingDownloadBytes != 25096552544 {
				t.Errorf("wrong offer: %+v", u)
			}
		}
		if got != tt.want {
			t.Errorf("offer %v: got %q, want %q", tt.fields, got, tt.want)
		}
	}
}

type weightServer struct {
	client   *KitClient
	mu       sync.Mutex
	status   []byte
	actions  []map[string]any
	response string
	onStatus func()
	onEvents func()
	onJob    func(http.ResponseWriter, *http.Request) bool
}

func newWeightServer(t *testing.T) *weightServer {
	t.Helper()
	s := &weightServer{status: weightStatus(t, "loaded", map[string]any{})}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		switch {
		case r.URL.Path == "/v1/library/status":
			data, fn := s.status, s.onStatus
			s.mu.Unlock()
			if fn != nil {
				fn()
			}
			_, _ = w.Write(data)
		case (r.URL.Path == libraryActions || r.URL.Path == lifecycleActions) && r.Method == http.MethodPost:
			var request map[string]any
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			}
			s.actions = append(s.actions, request)
			handle := s.onJob
			s.mu.Unlock()
			if handle != nil && handle(w, r) {
				return
			}
			w.WriteHeader(http.StatusAccepted)
			_, _ = fmt.Fprintf(w, `{"job_id":%q}`, r.Header.Get("X-LocalModels-Request"))
		case strings.HasSuffix(r.URL.Path, "/events"):
			req := s.actions[len(s.actions)-1]
			result, fn, handle := s.response, s.onEvents, s.onJob
			s.mu.Unlock()
			if handle != nil && handle(w, r) {
				return
			}
			if req["action"] == "cancel" {
				result = `{"ok":true}`
			} else {
				if fn != nil {
					fn()
				}
				if result == "" {
					result = fmt.Sprintf(`{"type":"result","ok":true,"staged":%t,"switched":%t}`, req["stage_only"] == true, req["apply_staged"] == true)
				}
			}
			exit := 0
			if strings.Contains(result, `"type":"error"`) || strings.Contains(result, `"ok":false`) {
				exit = 1
			}
			_, _ = fmt.Fprintf(w, "{\"data\":%s}\n{\"exit_code\":%d}\n", result, exit)
		default:
			s.mu.Unlock()
			t.Errorf("unexpected %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	client, err := NewKitClient(server.URL, strings.Repeat("k", 32))
	if err != nil {
		t.Fatal(err)
	}
	client.management = strings.Repeat("m", 32)
	t.Cleanup(client.Close)
	s.client = client
	return s
}

func (s *weightServer) library(t *testing.T, root string) *Library {
	t.Helper()
	module := filepath.Join(root, "localmodels")
	if err := os.MkdirAll(module, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(module, "model_management.py"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	l := New(Options{Tool: &Tool{ModuleDirectory: root}, WeightUpdatePath: filepath.Join(root, "approvals.json")})
	t.Cleanup(l.Close)
	l.weights.networkCost = func(context.Context) string { return "unmetered" }
	s.mu.Lock()
	snapshot, err := mapStatus(s.status, time.Now())
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	l.commit(snapshot, true)
	return l
}

func (s *weightServer) check(t *testing.T, l *Library, restore bool) {
	t.Helper()
	defer l.holdKit()()
	var target string
	if restore {
		target = weightModelID
	}
	l.tryWeightUpdate(t.Context(), s.client, l.toolHandle.Generation(), target)
}

func (s *weightServer) expect(t *testing.T, want ...map[string]any) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !reflect.DeepEqual(s.actions, want) {
		t.Fatalf("got %+v, want %+v", s.actions, want)
	}
	s.actions = nil
}

func approveWeight(t *testing.T, l *Library, action, id string) {
	t.Helper()
	request := Action{Name: action, Model: id, TargetRevision: weightRevision}
	if action != ActionPauseWeights {
		for _, m := range l.Snapshot().Models {
			if m.ID == id && m.WeightUpdate != nil {
				request.ApprovedDownloadBytes = &m.WeightUpdate.RemainingDownloadBytes
			}
		}
	}
	if refusal, ok := l.Act(t.Context(), request, time.Now().Add(time.Second)); !ok || refusal != nil {
		t.Fatalf("approval refused: %+v", refusal)
	}
}

func weightRequest(id, flag string) map[string]any {
	return map[string]any{"action": "upgrade_variant", "model": id, "target_model": id, "target_revision": weightRevision, flag: true}
}

func stagedWeights(t *testing.T, state string) []byte {
	return weightStatus(t, state, map[string]any{"remaining_download_bytes": 0, "staged_ready": true, "coexist_disk_need_bytes": 0})
}

func TestWeightUpdatePermissionNetworkAndOfflineRestart(t *testing.T) {
	s := newWeightServer(t)
	root := t.TempDir()
	l := s.library(t, root)
	s.check(t, l, false)
	s.expect(t)
	approveWeight(t, l, ActionUpdateWeights, weightModelID)
	approveWeight(t, l, ActionUpdateWeights, weightModelID)
	l.weights.networkCost = func(context.Context) string { return "unknown" }
	s.check(t, l, false)
	s.expect(t)
	approveWeight(t, l, ActionUpdateWeightsAnyNetwork, weightModelID)
	s.check(t, l, false)
	s.expect(t, weightRequest(weightModelID, "stage_only"))
	restarted := s.library(t, root)
	restarted.weights.networkCost = func(context.Context) string { t.Fatal("startup queried network"); return "unknown" }
	s.check(t, restarted, true)
	s.status = stagedWeights(t, "loaded")
	s.check(t, restarted, true)
	s.check(t, restarted, false)
	s.expect(t)
	s.status = stagedWeights(t, "idle")
	s.check(t, restarted, true)
	s.check(t, restarted, true)
	s.check(t, s.library(t, root), true)
	s.expect(t, weightRequest(weightModelID, "apply_staged"))
}

func TestWeightUpdateRejectsStaleOrBlockedTargets(t *testing.T) {
	for _, fields := range []map[string]any{nil, {"target_model_id": "other:Q8"}, {"schema_version": 3}, {"target_revision": strings.Repeat("b", 64)}, {"disk_free_bytes": 32}, {"blocked_reason": "future_block"}, {"in_progress": true}} {
		s := newWeightServer(t)
		l := s.library(t, t.TempDir())
		approveWeight(t, l, ActionUpdateWeights, weightModelID)
		s.status = weightStatus(t, "idle", fields)
		s.check(t, l, false)
		s.expect(t)
	}
}

func TestWeightUpdateForegroundWins(t *testing.T) {
	s := newWeightServer(t)
	s.status = stagedWeights(t, "idle")
	l := s.library(t, t.TempDir())
	approveWeight(t, l, ActionUpdateWeights, weightModelID)
	release := l.AcquireUse("localmodels-library/model")
	s.check(t, l, false)
	release()
	release = l.holdKit()
	s.check(t, l, false)
	release()
	leases := make(chan func(), 1)
	s.onStatus = func() { leases <- l.AcquireUse("localmodels-library/model") }
	s.check(t, l, true)
	select {
	case release := <-leases:
		release()
	case <-time.After(time.Second):
		t.Fatal("restore never attempted the idle check")
	}
	s.mu.Lock()
	s.onStatus = func() { approveWeight(t, l, ActionPauseWeights, weightModelID) }
	s.mu.Unlock()
	s.check(t, l, false)
	s.expect(t)
}

func TestWeightUpdatePreemptsOnlyTheMatchingTransfer(t *testing.T) {
	s := newWeightServer(t)
	l := s.library(t, t.TempDir())
	approveWeight(t, l, ActionUpdateWeights, weightModelID)
	started, finish := make(chan struct{}), make(chan struct{})
	s.onEvents = func() { close(started); <-finish }
	done := make(chan struct{})
	go func() { defer close(done); s.check(t, l, false) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("no download")
	}
	release := l.AcquireUse("localmodels-library/model")
	defer release()
	close(finish)
	<-done
	s.expect(t, weightRequest(weightModelID, "stage_only"), map[string]any{"action": "cancel", "model": weightModelID, "target_revision": weightRevision, "keep_partial": true})
	s.check(t, l, false)
	s.expect(t)
}

func (s *weightServer) addSibling(t *testing.T) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(s.status, &doc); err != nil {
		t.Fatal(err)
	}
	var other map[string]any
	if err := json.Unmarshal(s.status, &other); err != nil {
		t.Fatal(err)
	}
	sibling := other["models"].([]any)[0].(map[string]any)
	sibling["id"] = weightOtherID
	sibling["weight_update"].(map[string]any)["target_model_id"] = weightOtherID
	doc["models"] = append(doc["models"].([]any), sibling)
	s.status, _ = json.Marshal(doc)
	return doc
}

func TestWeightUpdateSameRevisionKeepsIDsSeparate(t *testing.T) {
	s := newWeightServer(t)
	doc := s.addSibling(t)
	root := t.TempDir()
	l := s.library(t, root)
	approveWeight(t, l, ActionUpdateWeights, weightModelID)
	if refusal, _ := l.Act(t.Context(), Action{Name: ActionPauseWeights, Model: weightOtherID, TargetRevision: weightRevision}, time.Now().Add(time.Second)); refusal == nil {
		t.Fatal("paused another model with the same revision")
	}
	approveWeight(t, l, ActionUpdateWeights, weightOtherID)
	approveWeight(t, l, ActionPauseWeights, weightModelID)
	s.response = `{"type":"error","code":"DOWNLOAD_FAILED"}`
	s.check(t, l, false)
	s.expect(t, weightRequest(weightOtherID, "stage_only"))
	s.check(t, l, false)
	s.expect(t)
	l = s.library(t, root)
	approveWeight(t, l, ActionUpdateWeights, weightModelID)
	s.response = ""
	s.check(t, l, false)
	s.expect(t, weightRequest(weightModelID, "stage_only"))
	var other map[string]any
	if err := json.Unmarshal(stagedWeights(t, "idle"), &other); err != nil {
		t.Fatal(err)
	}
	doc["models"].([]any)[0] = other["models"].([]any)[0]
	s.status, _ = json.Marshal(doc)
	s.check(t, s.library(t, root), true)
	s.check(t, s.library(t, root), false)
	s.expect(t, weightRequest(weightModelID, "apply_staged"))
}

func TestWeightUpdateCommitRefreshesFactsAndDefersBusy(t *testing.T) {
	for _, code := range []string{"JOB_RUNNING", "INVALID_STATE"} {
		t.Run(code, func(t *testing.T) {
			s := newWeightServer(t)
			root := t.TempDir()
			s.status = stagedWeights(t, "idle")
			l := s.library(t, root)
			now := time.Now()
			l.now = func() time.Time { return now }
			approveWeight(t, l, ActionUpdateWeights, weightModelID)
			var reads atomic.Int32
			s.onStatus = func() { reads.Add(1) }
			s.status = nil
			s.check(t, l, true)
			s.status = stagedWeights(t, "loaded")
			s.check(t, l, true)
			s.expect(t)
			s.status = stagedWeights(t, "idle")
			s.response = fmt.Sprintf(`{"type":"error","code":%q}`, code)
			s.check(t, l, true)
			s.check(t, l, false)
			s.check(t, s.library(t, root), true)
			s.expect(t, weightRequest(weightModelID, "apply_staged"))
			if reads.Load() != 3 {
				t.Fatalf("status reads before retry = %d", reads.Load())
			}
			now = now.Add(time.Minute)
			s.response = ""
			s.check(t, l, false)
			s.expect(t, weightRequest(weightModelID, "apply_staged"))
			if reads.Load() != 4 {
				t.Fatal("did not refresh facts before retry")
			}
		})
	}
}

func TestWeightUpdateInvalidReceiptReverifiedOnlyInBackground(t *testing.T) {
	s := newWeightServer(t)
	root := t.TempDir()
	l := s.library(t, root)
	approveWeight(t, l, ActionUpdateWeights, weightModelID)
	s.check(t, l, false)
	s.expect(t, weightRequest(weightModelID, "stage_only"))
	s.status = weightStatus(t, "idle", map[string]any{"remaining_download_bytes": 0, "coexist_disk_need_bytes": 0})
	l = s.library(t, root)
	now := time.Now()
	l.now = func() time.Time { return now }
	s.check(t, l, true)
	s.expect(t)
	s.check(t, l, false)
	now = now.Add(2 * time.Minute)
	s.check(t, l, false)
	s.expect(t, weightRequest(weightModelID, "stage_only"))
	s.status = stagedWeights(t, "idle")
	s.check(t, l, true)
	s.expect(t, weightRequest(weightModelID, "apply_staged"))
}

func TestWeightUpdateRollbackOrLostCommitDoesNotLoop(t *testing.T) {
	for _, response := range []string{`{"type":"error","code":"ENGINE_START_FAILED","rolled_back":true}`, `{"type":"error","code":"INVALID_STATE","rolled_back":true}`, `{"type":"result","ok":false}`} {
		s := newWeightServer(t)
		root := t.TempDir()
		s.status = stagedWeights(t, "idle")
		l := s.library(t, root)
		approveWeight(t, l, ActionUpdateWeights, weightModelID)
		s.response = response
		s.check(t, l, false)
		l = s.library(t, root)
		l.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
		s.check(t, l, true)
		s.status = weightStatus(t, "loaded", nil)
		s.check(t, l, false)
		s.expect(t, weightRequest(weightModelID, "apply_staged"))
	}
}

func TestWeightUpdateNoRequestsWithOldOrIndependentKit(t *testing.T) {
	s := newWeightServer(t)
	l := s.library(t, t.TempDir())
	var reads atomic.Int32
	s.onStatus = func() { reads.Add(1) }
	s.check(t, l, false)
	approveWeight(t, l, ActionUpdateWeights, weightModelID)
	s.client.management = ""
	s.check(t, l, false)
	if reads.Load() != 0 {
		t.Fatal("independent Kit was probed")
	}
	s.client.management = strings.Repeat("m", 32)
	s.status = weightStatus(t, "idle", nil)
	s.check(t, l, false)
	s.expect(t)
}

func TestWeightUpdateStaleConsentCannotExpand(t *testing.T) {
	s := newWeightServer(t)
	l := s.library(t, t.TempDir())
	limit := uint64(5096552544)
	for _, n := range []*uint64{nil, &limit} {
		if refusal, _ := l.Act(t.Context(), Action{Name: ActionUpdateWeights, Model: weightModelID, TargetRevision: weightRevision, ApprovedDownloadBytes: n}, time.Now().Add(time.Second)); refusal == nil {
			t.Fatal("accepted a larger transfer than the owner saw")
		}
	}
	s.check(t, l, false)
	s.expect(t)
}

func TestWeightUpdateChecksumRequoteRequiresFreshApproval(t *testing.T) {
	const full = uint64(12 << 20)
	for _, tt := range []struct {
		name, action string
		budget       uint64
	}{
		{"unmetered", ActionUpdateWeights, 8 << 20},
		{"metered", ActionUpdateWeightsAnyNetwork, 8 << 20},
		{"unverified complete file", ActionUpdateWeightsAnyNetwork, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newWeightServer(t)
			quote := func(remaining uint64) []byte {
				return weightStatus(t, "idle", map[string]any{
					"download_bytes": full, "remaining_download_bytes": remaining,
					"resumable_bytes": full - remaining, "coexist_disk_need_bytes": remaining,
				})
			}
			root := t.TempDir()
			s.status = quote(tt.budget)
			l := s.library(t, root)
			approveWeight(t, l, tt.action, weightModelID)
			s.response = `{"type":"error","code":"CHECKSUM_MISMATCH"}`
			s.check(t, l, false)
			s.expect(t, weightRequest(weightModelID, "stage_only"))
			if tt.budget != 0 {
				// The first bad mirror leaves the same prefix. Repeating the
				// transfer would spend the same budget twice.
				l.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
				s.check(t, l, false)
				s.expect(t)
				l = s.library(t, root)
				s.check(t, l, false)
				s.expect(t)
				approveWeight(t, l, tt.action, weightModelID)
				s.check(t, l, false)
				s.expect(t, weightRequest(weightModelID, "stage_only"))
			}
			s.status = quote(full)
			snap, err := mapStatus(s.status, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			l.commit(snap, true)
			for _, lib := range []*Library{l, s.library(t, root)} {
				u := lib.Snapshot().Models[0].WeightUpdate
				if u.State != "paused" || u.RemainingDownloadBytes != full || u.VerificationFailed == nil || !*u.VerificationFailed {
					t.Fatalf("did not publish increased quote: %+v", u)
				}
				stale := Action{Name: tt.action, Model: weightModelID, TargetRevision: weightRevision, ApprovedDownloadBytes: &tt.budget}
				if lib.changeWeightGrant(stale) == nil {
					t.Fatal("accepted stale consent after a checksum mismatch")
				}
				lib.now = func() time.Time { return time.Now().Add(time.Hour) }
				s.check(t, lib, true)
				s.check(t, lib, false)
				s.expect(t)
				l = lib
			}
			s.response = ""
			approveWeight(t, l, tt.action, weightModelID)
			s.check(t, l, false)
			s.expect(t, weightRequest(weightModelID, "stage_only"))
		})
	}
}

func TestWeightUpdateFailedTransferDoesNotSpendTwice(t *testing.T) {
	for _, tt := range []struct {
		name, action, progress string
	}{
		{"metered without progress", ActionUpdateWeightsAnyNetwork, ""},
		{"lost acknowledgement", ActionUpdateWeights, "lost"},
		{"partial transfer", ActionUpdateWeights, "partial"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newWeightServer(t)
			root := t.TempDir()
			l := s.library(t, root)
			approveWeight(t, l, tt.action, weightModelID)
			s.response = `{"type":"error","code":"DOWNLOAD_FAILED"}`
			s.onJob = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodPost {
					return false
				}
				if tt.progress == "partial" {
					_, _ = fmt.Fprintln(w, `{"data":{"type":"progress","phase":"download","done_bytes":4194304,"total_bytes":12582912}}`)
				}
				return tt.progress == "lost"
			}
			s.check(t, l, false)
			s.expect(t, weightRequest(weightModelID, "stage_only"))
			for _, lib := range []*Library{l, s.library(t, root)} {
				lib.now = func() time.Time { return time.Now().Add(24 * time.Hour) }
				s.check(t, lib, false)
				s.check(t, lib, true)
				s.expect(t)
			}
		})
	}
}

func TestWeightUpdateShrinkingAllowanceSurvivesRestart(t *testing.T) {
	s := newWeightServer(t)
	root := t.TempDir()
	l := s.library(t, root)
	approveWeight(t, l, ActionUpdateWeights, weightModelID)
	l.weights.networkCost = func(context.Context) string { return "metered" }
	s.status = weightStatus(t, "loaded", map[string]any{"remaining_download_bytes": 5096552544, "resumable_bytes": 20000000000})
	s.check(t, l, false)
	s.status = weightStatus(t, "loaded", map[string]any{})
	reopened := s.library(t, root)
	s.check(t, reopened, false)
	s.expect(t)
	approveWeight(t, reopened, ActionUpdateWeights, weightModelID)
	s.check(t, reopened, false)
	s.expect(t, weightRequest(weightModelID, "stage_only"))
}

func TestWeightUpdateDoesNotRepeatSuccessfulOrInterruptedStage(t *testing.T) {
	for _, completed := range []bool{true, false} {
		t.Run(fmt.Sprintf("completed=%t", completed), func(t *testing.T) {
			s := newWeightServer(t)
			root := t.TempDir()
			l := s.library(t, root)
			approveWeight(t, l, ActionUpdateWeights, weightModelID)
			if completed {
				s.check(t, l, false)
				s.expect(t, weightRequest(weightModelID, "stage_only"))
			} else {
				// A crash left a reservation with no terminal receipt.
				w := l.weights
				w.mu.Lock()
				g := w.grants[weightModelID]
				g.Staging = true
				err := w.saveLocked(weightModelID, g)
				w.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
			}
			reopened := s.library(t, root)
			s.check(t, reopened, true)
			s.check(t, reopened, false)
			reopened.now = func() time.Time { return time.Now().Add(24 * time.Hour) }
			s.check(t, reopened, false)
			s.expect(t)
		})
	}
}

func TestWeightUpdatePausedOnSpaceOrTransferChange(t *testing.T) {
	s := newWeightServer(t)
	s.status = weightStatus(t, "loaded", map[string]any{"remaining_download_bytes": 5096552544, "resumable_bytes": 20000000000, "paused": true})
	root := t.TempDir()
	l := s.library(t, root)
	approveWeight(t, l, ActionUpdateWeights, weightModelID)
	s.status = weightStatus(t, "loaded", map[string]any{"disk_free_bytes": 1, "remaining_download_bytes": 5096552544})
	restarted := s.library(t, root)
	offer := restarted.Snapshot().Models[0].WeightUpdate
	if offer.State != "disk_insufficient" || offer.CanPause == nil || !*offer.CanPause {
		t.Fatalf("cannot revoke blocked grant: %+v", offer)
	}
	s.check(t, restarted, false)
	s.status = weightStatus(t, "loaded", map[string]any{})
	s.check(t, restarted, false)
	s.expect(t)
	if u := s.library(t, root).Snapshot().Models[0].WeightUpdate; u.State != "paused" || u.RemainingDownloadBytes != 25096552544 {
		t.Fatalf("lost partial increased consent: %+v", u)
	}
}

func TestWeightUpdateRestartReconcilesOnlyOwnedStage(t *testing.T) {
	s := newWeightServer(t)
	root := t.TempDir()
	l := s.library(t, root)
	approveWeight(t, l, ActionUpdateWeights, weightModelID)
	s.status = weightStatus(t, "loaded", map[string]any{"in_progress": true})
	s.check(t, l, false)
	s.expect(t)
	w := l.weights
	w.mu.Lock()
	g := w.grants[weightModelID]
	g.Staging = true
	err := w.saveLocked(weightModelID, g)
	w.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	orphan := s.library(t, root)
	approveWeight(t, orphan, ActionPauseWeights, weightModelID)
	s.check(t, orphan, false)
	s.expect(t, map[string]any{"action": "cancel", "model": weightModelID, "target_revision": weightRevision, "keep_partial": true})
	s.status = weightStatus(t, "idle", map[string]any{"paused": true})
	s.check(t, orphan, false)
	s.check(t, s.library(t, root), false)
	s.expect(t)
}

func TestWeightUpdateBoundsRetriesAndDeduplicatesStage(t *testing.T) {
	s := newWeightServer(t)
	root := t.TempDir()
	l := s.library(t, root)
	approveWeight(t, l, ActionUpdateWeights, weightModelID)
	s.response = `{"type":"error","code":"DOWNLOAD_FAILED"}`
	now := time.Now()
	l.now = func() time.Time { return now }
	for i := 0; i < 3; i++ {
		s.check(t, l, false)
		s.check(t, l, false)
		s.expect(t, weightRequest(weightModelID, "stage_only"))
		now = now.Add(3 * time.Minute)
	}
	s.check(t, l, false)
	s.expect(t)
	restarted := s.library(t, root)
	if u := restarted.Snapshot().Models[0].WeightUpdate; u.State != "failed" {
		t.Fatalf("update not stopped: %+v", u)
	}
	approveWeight(t, restarted, ActionUpdateWeights, weightModelID)
	s.response = ""
	s.check(t, restarted, false)
	s.check(t, restarted, false)
	s.check(t, s.library(t, root), false)
	s.expect(t, weightRequest(weightModelID, "stage_only"))
}

func TestWeightUpdateRevocationSurvivesRestart(t *testing.T) {
	s := newWeightServer(t)
	root := t.TempDir()
	s.status = stagedWeights(t, "idle")
	l := s.library(t, root)
	approveWeight(t, l, ActionUpdateWeights, weightModelID)
	if refusal, _ := l.Act(t.Context(), Action{Name: ActionPauseWeights, Model: weightOtherID, TargetRevision: weightRevision}, time.Now().Add(time.Second)); refusal == nil {
		t.Fatal("revoked wrong model")
	}
	approveWeight(t, l, ActionPauseWeights, weightModelID)
	s.check(t, s.library(t, root), true)
	s.expect(t)
}

func TestWeightUpdateCommitDoesNotHoldTheFirstLoad(t *testing.T) {
	s := newWeightServer(t)
	s.status = stagedWeights(t, "idle")
	l := s.library(t, t.TempDir())
	approveWeight(t, l, ActionUpdateWeights, weightModelID)
	started, finish := make(chan struct{}), make(chan struct{})
	s.onEvents = func() { close(started); <-finish }
	done := make(chan struct{})
	go func() { defer close(done); s.check(t, l, true) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		close(finish)
		t.Fatal("no commit")
	}
	// Start has a bounded wait for this model only. Other loads and
	// foreground leases remain independent of the commit response.
	if !l.waitWeightCommit(t.Context(), weightOtherID, time.Now().Add(time.Second)) {
		t.Error("an unrelated model joined the transaction")
	}
	if l.waitWeightCommit(t.Context(), weightModelID, time.Now().Add(20*time.Millisecond)) {
		t.Error("owner Start raced the outstanding commit")
	}
	release := l.AcquireUse("localmodels-library/model")
	defer release()
	l.mu.Lock()
	turn := l.ensures[weightModelID]
	held := turn != nil && len(turn.turn) > 0
	l.mu.Unlock()
	close(finish)
	<-done
	if !l.waitWeightCommit(t.Context(), weightModelID, time.Now().Add(time.Second)) {
		t.Error("commit did not release Start")
	}
	if held {
		t.Fatal("a slow commit response blocked foreground model loading")
	}
	s.expect(t, weightRequest(weightModelID, "apply_staged"))
}

func TestWeightUpdateIdleTransitionWakesOnce(t *testing.T) {
	s := newWeightServer(t)
	s.status = stagedWeights(t, "loaded")
	l := s.library(t, t.TempDir())
	approveWeight(t, l, ActionUpdateWeights, weightModelID)
	select {
	case <-l.weights.wake:
	default:
	}
	for i, state := range []string{"loaded", "idle", "idle"} {
		snapshot, err := mapStatus(stagedWeights(t, state), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		l.commit(snapshot, true)
		woken := false
		select {
		case <-l.weights.wake:
			woken = true
		default:
		}
		if woken != (i == 1) {
			t.Fatalf("transition %d to %s: wake=%t", i, state, woken)
		}
	}
}

func TestWeightUpdateUnknownNetworkDirectGrantAndRestart(t *testing.T) {
	s := newWeightServer(t)
	root := t.TempDir()
	l := s.library(t, root)
	l.weights.networkCost = func(context.Context) string { return "unknown" }
	// A slow or unavailable path probe must not hide the choices at first paint.
	view, err := mapStatus(s.status, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if cost := l.commit(view, true).Models[0].WeightUpdate.NetworkCost; cost != "unknown" {
		t.Fatalf("initial cost = %q", cost)
	}
	approveWeight(t, l, ActionUpdateWeightsAnyNetwork, weightModelID)
	reopened := s.library(t, root)
	reopened.weights.networkCost = func(context.Context) string { return "unknown" }
	s.check(t, reopened, false)
	s.expect(t)
	s.check(t, l, false)
	s.expect(t, weightRequest(weightModelID, "stage_only"))
}

func TestWeightUpdateNetworkCost(t *testing.T) {
	for _, test := range []struct{ platform, value, want string }{
		{"linux", "u 2", "unmetered"},
		{"linux", "u 1", "metered"},
		{"linux", "u 0", "unknown"},
		{"linux", "u 3", "unknown"},
		{"linux", "u 4", "unknown"},
		{"linux", "unmetered", "unknown"},
		{"darwin", "unmetered", "unmetered"},
		{"darwin", "metered", "metered"},
		{"darwin", "unknown", "unknown"},
		{"windows", "metered", "metered"},
		{"windows", "unmetered", "unmetered"},
		{"windows", "", "unknown"},
		{"other", "unmetered", "unknown"},
	} {
		if got := parseNetworkCost(test.platform, test.value); got != test.want {
			t.Errorf("%s %q: got %s, want %s", test.platform, test.value, got, test.want)
		}
	}
}

func TestWeightUpdateExpiredCostHintNeverStartsTransfer(t *testing.T) {
	s := newWeightServer(t)
	s.status = weightStatus(t, "idle", map[string]any{"remaining_download_bytes": 0, "coexist_disk_need_bytes": 0})
	l := s.library(t, t.TempDir())
	now := time.Now()
	l.now = func() time.Time { return now }
	read := func() string {
		snap, err := mapStatus(s.status, now)
		if err != nil {
			t.Fatal(err)
		}
		return l.commit(snap, true).Models[0].WeightUpdate.NetworkCost
	}
	l.sampleNetworkCost(t.Context())
	if cost := read(); cost != "unmetered" {
		t.Fatalf("cost = %q", cost)
	}
	now = now.Add(time.Minute)
	if cost := read(); cost != "unknown" {
		t.Fatalf("expired cost = %q", cost)
	}
	l.weights.networkCost = func(context.Context) string { return "metered" }
	approveWeight(t, l, ActionUpdateWeights, weightModelID)
	s.check(t, l, false)
	s.expect(t)
	if cost := read(); cost != "metered" || l.Snapshot().Models[0].WeightUpdate.State != "waiting_for_network" {
		t.Fatalf("unverified zero-byte update did not wait: %s", cost)
	}
	s.status = stagedWeights(t, "idle")
	s.check(t, l, true)
	s.expect(t, weightRequest(weightModelID, "apply_staged"))
}

func TestWeightUpdateExceptionCannotExpandOrCrossModels(t *testing.T) {
	s := newWeightServer(t)
	s.status = weightStatus(t, "loaded", map[string]any{"remaining_download_bytes": 5096552544, "resumable_bytes": 20000000000, "paused": true})
	l := s.library(t, t.TempDir())
	l.weights.networkCost = func(context.Context) string { return "unknown" }
	l.sampleNetworkCost(t.Context())
	snap, err := mapStatus(s.status, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	l.commit(snap, true)
	limit := uint64(5096552544)
	for _, bad := range []Action{
		{Name: ActionUpdateWeightsAnyNetwork, Model: weightOtherID, TargetRevision: weightRevision, ApprovedDownloadBytes: &limit},
		{Name: ActionUpdateWeightsAnyNetwork, Model: weightModelID, TargetRevision: strings.Repeat("c", 64), ApprovedDownloadBytes: &limit},
	} {
		if refusal := l.changeWeightGrant(bad); refusal == nil {
			t.Fatal("accepted a stale or mismatched exception")
		}
	}
	approveWeight(t, l, ActionUpdateWeightsAnyNetwork, weightModelID)
	s.status = weightStatus(t, "loaded", map[string]any{})
	s.check(t, l, false)
	s.expect(t)
	snap, err = mapStatus(s.status, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	l.commit(snap, true)
	if refusal := l.changeWeightGrant(Action{Name: ActionUpdateWeightsAnyNetwork, Model: weightModelID, TargetRevision: weightRevision, ApprovedDownloadBytes: &limit}); refusal == nil {
		t.Fatal("accepted stale partial budget")
	}
}

func TestWeightUpdateRestoreProbeBudgetEndsAtSubmission(t *testing.T) {
	s := newWeightServer(t)
	s.status = stagedWeights(t, "idle")
	l := s.library(t, t.TempDir())
	approveWeight(t, l, ActionUpdateWeights, weightModelID)
	probe, cancel := context.WithCancel(t.Context())
	defer cancel()
	started, finish := make(chan struct{}), make(chan struct{})
	s.onEvents = func() { close(started); <-finish }
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer l.holdKit()()
		l.tryWeightUpdate(probe, s.client, l.toolHandle.Generation(), weightModelID)
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		close(finish)
		t.Fatal("commit not submitted")
	}
	cancel()
	select {
	case <-done:
		t.Error("restore could start before the submitted commit finished")
	case <-time.After(50 * time.Millisecond):
	}
	close(finish)
	<-done
	s.expect(t, weightRequest(weightModelID, "apply_staged"))
	if g := l.weights.grants[weightModelID]; g.Revision != "" {
		t.Fatalf("acknowledged commit retained a grant: %+v", g)
	}
}

func TestWeightUpdateRefusedSubmission(t *testing.T) {
	for _, scenario := range []string{"refused", "invalid_action", "unsupported_media_type", "request_too_large", "unavailable", "unknown", "untraced dial", "accepted before refused dial", "newer job"} {
		t.Run(scenario, func(t *testing.T) {
			s := newWeightServer(t)
			s.status = stagedWeights(t, "idle")
			root := t.TempDir()
			l := s.library(t, root)
			approveWeight(t, l, ActionUpdateWeights, weightModelID)
			closed := httptest.NewServer(http.NotFoundHandler())
			closed.Close()
			next := strings.Repeat("f", 32)
			var posts, reads atomic.Int32
			var first string
			rt := s.client.http.Transport
			s.client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/jobs/") && posts.Load() == 1 {
					reads.Add(1)
					return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody}, nil
				}
				if r.Method != http.MethodPost || posts.Add(1) != 1 {
					return rt.RoundTrip(r)
				}
				first = r.Header.Get("X-LocalModels-Request")
				// Produce a real failed TCP dial, including after a delivered
				// POST to make sure a later dial cannot erase that receipt.
				ctx := r.Context()
				switch scenario {
				case "invalid_action", "unsupported_media_type", "request_too_large", "unavailable", "unknown":
					code := map[string]int{"invalid_action": 400, "unsupported_media_type": 415, "request_too_large": 413, "unavailable": 503, "unknown": 400}[scenario]
					return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(fmt.Sprintf(`{"error":%q}`, scenario)))}, nil
				case "untraced dial":
					ctx = t.Context()
				case "accepted before refused dial":
					resp, err := rt.RoundTrip(r)
					if err != nil {
						t.Fatal(err)
					}
					_ = resp.Body.Close()
				case "newer job":
					w := l.weights
					w.mu.Lock()
					g := w.grants[weightModelID]
					g.CommitID = next
					err := w.saveLocked(weightModelID, g)
					w.mu.Unlock()
					if err != nil {
						t.Fatal(err)
					}
				}
				req := r.Clone(ctx)
				req.URL.Host = strings.TrimPrefix(closed.URL, "http://")
				req.Body, _ = r.GetBody()
				return rt.RoundTrip(req)
			})
			s.check(t, l, true)
			restarted := s.library(t, root)
			s.check(t, restarted, true)
			s.check(t, restarted, false)
			_, g := restarted.weights.commit()
			if posts.Load() != 1 || first == "" {
				t.Fatalf("unexpected submissions: %d", posts.Load())
			}
			switch scenario {
			case "refused", "invalid_action", "unsupported_media_type", "request_too_large":
				if reads.Load() != 0 || g.CommitID != "" || !restarted.waitWeightCommit(t.Context(), weightModelID, time.Now()) {
					t.Fatalf("rejected submission fenced Start: reads=%d grant=%+v", reads.Load(), g)
				}
				if state := restarted.Snapshot().Models[0].WeightUpdate.State; state != "paused" {
					t.Fatalf("expected fresh approval, got %s", state)
				}
				approveWeight(t, restarted, ActionUpdateWeights, weightModelID)
				s.check(t, restarted, false)
				s.expect(t, weightRequest(weightModelID, "apply_staged"))
			case "newer job":
				if g.CommitID != next {
					t.Fatalf("lost newer job: %+v", g)
				}
			default:
				if g.CommitID != first || reads.Load() == 0 || restarted.waitWeightCommit(t.Context(), weightModelID, time.Now()) {
					t.Fatalf("ambiguous delivery lost original receipt: %+v", g)
				}
			}
		})
	}
}

func TestWeightUpdateRecoverLostReceiptAcrossRestart(t *testing.T) {
	s := newWeightServer(t)
	s.status = stagedWeights(t, "idle")
	root := t.TempDir()
	l := s.library(t, root)
	approveWeight(t, l, ActionUpdateWeights, weightModelID)
	var key atomic.Value
	var readable atomic.Bool
	var reads atomic.Int32
	s.onJob = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPost {
			id := r.Header.Get("X-LocalModels-Request")
			key.Store(id)
			// The server accepted the mutation, but the response was lost.
			w.WriteHeader(http.StatusAccepted)
			return true
		}
		if r.URL.Path != "/v1/jobs/"+key.Load().(string)+"/events" {
			t.Errorf("read a different job: %s", r.URL.Path)
		}
		reads.Add(1)
		if readable.Load() {
			return false
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		return true
	}
	s.check(t, l, true)
	if reads.Load() == 0 || l.weights.grants[weightModelID].Failures != 0 {
		t.Error("lost submission response was treated as a failed commit")
	}
	if l.waitWeightCommit(t.Context(), weightModelID, time.Now().Add(time.Second)) {
		t.Error("Start could race an unresolved operation")
	}
	restarted := s.library(t, root)
	if state := restarted.Snapshot().Models[0].WeightUpdate.State; state != "applying" {
		t.Errorf("unresolved commit projected as %s", state)
	}
	readable.Store(true)
	s.check(t, restarted, true)
	if g := restarted.weights.grants[weightModelID]; g.Revision != "" {
		t.Errorf("did not consume the recovered receipt: %+v", g)
	}
	s.check(t, restarted, false)
	s.expect(t, weightRequest(weightModelID, "apply_staged"))
}

func (s *weightServer) beforeRestore(ctx context.Context, l *Library) error {
	defer l.holdKit()()
	return l.beforeWeightRestore(ctx, s.client, l.toolHandle.Generation(), weightModelID)
}

func TestWeightUpdateExpiredProbePreservesConsent(t *testing.T) {
	s := newWeightServer(t)
	s.status = stagedWeights(t, "idle")
	root := t.TempDir()
	l := s.library(t, root)
	approveWeight(t, l, ActionUpdateWeights, weightModelID)
	l.statusTimeout = 50 * time.Millisecond
	resume := make(chan struct{})
	s.onStatus = func() { <-resume }
	err := s.beforeRestore(t.Context(), l)
	close(resume)
	if err != nil {
		t.Fatalf("status timeout blocked ordinary restore: %v", err)
	}
	s.expect(t)
	restarted := s.library(t, root)
	if err := s.beforeRestore(t.Context(), restarted); err != nil {
		t.Fatal(err)
	}
	s.expect(t, weightRequest(weightModelID, "apply_staged"))
}

func TestWeightUpdateReadOnlyRecovery(t *testing.T) {
	for _, test := range []string{"submission timeout", "stream disconnected", "canceled restore", "daemon shutdown"} {
		t.Run(test, func(t *testing.T) {
			s := newWeightServer(t)
			s.status = stagedWeights(t, "idle")
			root := t.TempDir()
			l := s.library(t, root)
			approveWeight(t, l, ActionUpdateWeights, weightModelID)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var reads atomic.Int32
			s.client.http.Timeout = 250 * time.Millisecond
			s.onJob = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodPost {
					switch test {
					case "submission timeout":
						w.WriteHeader(http.StatusAccepted)
						w.(http.Flusher).Flush()
						<-r.Context().Done()
						return true
					case "canceled restore":
						cancel()
					case "daemon shutdown":
						l.stop()
					}
					return false
				}
				return reads.Add(1) <= 2 && test == "stream disconnected"
			}
			err := s.beforeRestore(ctx, l)
			switch test {
			case "canceled restore":
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("restore cancellation lost: %v", err)
				}
			case "daemon shutdown":
				if err == nil {
					t.Fatal("shutdown allowed concurrent restore")
				}
				l = s.library(t, root)
				if err := s.beforeRestore(t.Context(), l); err != nil {
					t.Fatal(err)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
			}
			if reads.Load() == 0 || l.weights.grants[weightModelID].Revision != "" {
				t.Fatal("did not recover the original success receipt")
			}
			s.check(t, l, false)
			s.expect(t, weightRequest(weightModelID, "apply_staged"))
		})
	}
}

func TestWeightUpdateLostServerJobRechecksDeployment(t *testing.T) {
	for _, test := range []string{"no longer offered", "same revision", "status unavailable", "absent", "failed"} {
		t.Run(test, func(t *testing.T) {
			s := newWeightServer(t)
			s.status = stagedWeights(t, "idle")
			root := t.TempDir()
			l := s.library(t, root)
			approveWeight(t, l, ActionUpdateWeights, weightModelID)
			var reads atomic.Int32
			s.onStatus = func() { reads.Add(1) }
			after := weightStatus(t, "idle", nil)
			switch test {
			case "same revision":
				after = stagedWeights(t, "idle")
			case "status unavailable":
				after = nil
			case "absent", "failed":
				after = weightStatus(t, test, nil)
			}
			s.onJob = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodPost {
					s.mu.Lock()
					s.status = after
					s.mu.Unlock()
					return false
				}
				w.WriteHeader(http.StatusNotFound)
				return true
			}
			err := s.beforeRestore(t.Context(), l)
			if (err != nil) != (test != "no longer offered") || reads.Load() != 2 {
				t.Fatalf("restore=%v, status reads=%d", err, reads.Load())
			}
			g := l.weights.grants[weightModelID]
			if g.Failures != 0 || g.Approved || (g.CommitID != "") != (err != nil) {
				t.Fatalf("wrong reconciliation: %+v", g)
			}
			if test == "no longer offered" && g.Revision != "" {
				t.Fatal("stale approval survived deployment change")
			}
			s.check(t, l, false)
			if reads.Load() != 2 {
				t.Fatal("immediate retry after an uncertain transaction")
			}
			if test == "failed" || test == "absent" {
				if l.weights.pending(l.now().Add(time.Hour), false) {
					t.Fatal("kept polling without a usable model")
				}
				returned, err := mapStatus(stagedWeights(t, "idle"), l.now())
				if err != nil {
					t.Fatal(err)
				}
				l.commit(returned, true)
				if model, job := l.weights.commit(); model != weightModelID || job.CommitID != g.CommitID || !l.weights.pending(l.now(), false) {
					t.Fatal("returning row did not resume the original receipt")
				}
			}
			s.mu.Lock()
			s.status = stagedWeights(t, "idle")
			s.mu.Unlock()
			restarted := s.library(t, root)
			if test != "no longer offered" {
				if err := s.beforeRestore(t.Context(), restarted); err == nil {
					t.Fatal("a missing job and the same staged row let restore race an orphan")
				}
				if restarted.waitWeightCommit(t.Context(), weightModelID, time.Now().Add(time.Second)) {
					t.Fatal("missing receipt allowed Start during an unconfirmed switch")
				}
				if !restarted.waitWeightCommit(t.Context(), weightOtherID, time.Now().Add(time.Second)) {
					t.Fatal("missing job blocked an unrelated load")
				}
				if _, next := restarted.weights.commit(); next.CommitID != g.CommitID {
					t.Fatal("a missing receipt erased the original job")
				}
				s.mu.Lock()
				s.onJob = nil
				s.mu.Unlock()
			}
			if err := s.beforeRestore(t.Context(), restarted); err != nil {
				t.Fatal(err)
			}
			s.expect(t, weightRequest(weightModelID, "apply_staged"))
		})
	}
}

func TestWeightUpdateOriginalReceiptRequiresTerminalEvidence(t *testing.T) {
	const switched = `{"data":{"type":"result","ok":true,"switched":true}}` + "\n"
	const intact = `{"data":{"type":"error","ok":false,"code":"INVALID_STATE","old_intact":true}}` + "\n"
	for _, tc := range []struct{ name, stream, outcome string }{
		{"missing exit", switched, "unknown"},
		{"failure without exit", intact, "unknown"},
		{"interrupted before commit", intact + `{"exit_code":1}`, "failed"},
		{"success", switched + `{"exit_code":0}`, "success"},
		{"conflicting exit", switched + `{"exit_code":1}`, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newWeightServer(t)
			s.actions = []map[string]any{weightRequest(weightModelID, "apply_staged")}
			var reads atomic.Int32
			s.onJob = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method != http.MethodGet || r.URL.Path != "/v1/jobs/original/events" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				if reads.Add(1) == 1 {
					_, _ = fmt.Fprint(w, strings.Split(tc.stream, "\n")[0]+"\n")
				} else {
					_, _ = fmt.Fprint(w, tc.stream)
				}
				return true
			}
			result, _ := followWeightJob(t.Context(), &kitJob{client: s.client, id: "original"}, true)
			if result != tc.outcome || reads.Load() != 2 {
				t.Fatalf("receipt %s after %d reads, want %s", result, reads.Load(), tc.outcome)
			}
		})
	}
}

func TestWeightUpdateOwnerStartWhileUnconfirmed(t *testing.T) {
	for _, name := range []string{"pending", "missing", "stopped", "other stopped", "different selection", "no startup request"} {
		t.Run(name, func(t *testing.T) {
			s := newWeightServer(t)
			s.status = weightStatus(t, "idle", nil)
			root := t.TempDir()
			l := s.library(t, root)
			tool := l.currentTool()
			tool.StateDirectory = filepath.Join(root, "state")
			tool.Python = filepath.Join(root, "localmodels", "model_management.py")
			l.toolHandle = NewToolHandle(tool)
			gen := l.toolHandle.Generation()
			g := weightGrant{Revision: weightRevision, CommitID: strings.Repeat("c", 32), missingReceipt: name == "missing"}
			if err := l.weights.saveLocked(weightModelID, g); err != nil {
				t.Fatal(err)
			}
			selectModel := func(id string) {
				t.Helper()
				if err := os.WriteFile(PlanFile(tool.StateDirectory), fmt.Appendf(nil, `{"model_id":%q}`, id), 0600); err != nil {
					t.Fatal(err)
				}
			}
			selectModel(weightModelID)
			if name != "no startup request" {
				l.weightRestore = &weightRestoreIntent{model: weightModelID, jobID: g.CommitID, request: lifecycleRequest{Action: "restore", Fallback: weightModelID}, gen: gen}
			}
			intent := l.weightRestore
			start := func() {
				t.Helper()
				ref, answered := l.Act(t.Context(), Action{Name: ActionLoad, Model: weightModelID}, time.Now().Add(time.Second))
				if !answered || ref == nil || ref.Code != "JOB_RUNNING" {
					t.Fatalf("pending Start: answered=%v refusal=%+v", answered, ref)
				}
				if l.weightRestore != intent {
					t.Fatal("Start replaced the original startup intent")
				}
			}
			if err := WriteResumeLocalModels(tool.StateDirectory, []string{weightModelID, weightOtherID}); err != nil {
				t.Fatal(err)
			}
			start()
			start()
			if !l.waitWeightCommit(t.Context(), weightOtherID, time.Now().Add(time.Second)) {
				t.Fatal("unrelated Start blocked")
			}
			switch name {
			case "stopped", "other stopped":
				id := weightModelID
				if name == "other stopped" {
					id = weightOtherID
				}
				l.Act(t.Context(), Action{Name: ActionUnload, Model: id}, time.Now().Add(time.Second))
			case "different selection":
				selectModel(weightOtherID)
			}
			s.actions = []map[string]any{weightRequest(weightModelID, "apply_staged")}
			s.onJob = func(w http.ResponseWriter, r *http.Request) bool {
				receipt := r.URL.Path == "/v1/jobs/"+g.CommitID+"/events"
				if receipt || r.URL.Path == lifecycleActions {
					// Start can also race the receipt read or arrive after
					// the grant is cleared and restore has been dispatched.
					ref, answered := l.Act(t.Context(), Action{Name: ActionLoad, Model: weightModelID}, time.Now().Add(time.Second))
					if !answered || ref == nil || ref.Code != "JOB_RUNNING" {
						t.Errorf("concurrent Start: answered=%v refusal=%+v", answered, ref)
					}
				}
				if receipt {
					_, _ = fmt.Fprintln(w, `{"data":{"type":"result","ok":true,"switched":true}}`+"\n"+`{"exit_code":0}`)
				}
				return receipt
			}
			s.response = `{"schema":"localmodels.model-lifecycle/v1","result":{"restored":["` + weightModelID + `"]}}`
			for range 2 {
				s.check(t, l, false)
			}
			want := []map[string]any{weightRequest(weightModelID, "apply_staged")}
			if name == "pending" || name == "missing" || name == "other stopped" {
				want = append(want, map[string]any{"action": "restore", "fallback": weightModelID})
			}
			s.expect(t, want...)
			if !l.waitWeightCommit(t.Context(), weightModelID, time.Now().Add(time.Second)) {
				t.Fatal("settled job blocked Start")
			}
			if name == "stopped" || name == "different selection" {
				if ids, ok := ReadResumeLocalModels(tool.StateDirectory); !ok || !reflect.DeepEqual(ids, []string{weightOtherID}) {
					t.Errorf("stale queued warmup or lost sibling: %v", ids)
				}
			}
		})
	}
}

func TestWeightUpdateLateWarmupHonorsCurrentIntentOnce(t *testing.T) {
	for _, name := range []string{"unchanged", "stopped", "different selection", "active request", "already loaded", "not selected", "stale job"} {
		t.Run(name, func(t *testing.T) {
			s := newWeightServer(t)
			s.status = weightStatus(t, "idle", nil)
			root := t.TempDir()
			l := s.library(t, root)
			tool := l.currentTool()
			tool.StateDirectory = filepath.Join(root, "state")
			l.toolHandle = NewToolHandle(tool)
			if name != "not selected" {
				selected := weightModelID
				if name == "different selection" {
					selected = weightOtherID
				}
				if err := os.WriteFile(PlanFile(tool.StateDirectory), fmt.Appendf(nil, `{"model_id":%q}`, selected), 0600); err != nil {
					t.Fatal(err)
				}
			}
			gen := l.toolHandle.Generation()
			l.weightRestore = &weightRestoreIntent{model: weightModelID, jobID: "original", request: lifecycleRequest{Action: "restore", Fallback: weightModelID}, gen: gen}
			switch name {
			case "stopped":
				l.Act(t.Context(), Action{Name: ActionUnload, Model: weightModelID}, time.Now().Add(time.Second))
			case "active request":
				defer l.AcquireUse("localmodels-library/model")()
			case "already loaded":
				s.status = weightStatus(t, "loaded", nil)
			case "stale job":
				l.weightRestore.jobID = "other"
			}
			s.response = `{"schema":"localmodels.model-lifecycle/v1","result":{"restored":["` + weightModelID + `"]}}`
			defer l.holdKit()()
			for range 2 {
				l.resumeWeightRestore(t.Context(), s.client, gen, weightModelID, "original")
			}
			if name == "unchanged" {
				s.expect(t, map[string]any{"action": "restore", "fallback": weightModelID})
			} else {
				s.expect(t)
			}
		})
	}
}

func TestWeightUpdateMissingReceiptDoesNotBlockOtherUpdate(t *testing.T) {
	s := newWeightServer(t)
	s.status = stagedWeights(t, "idle")
	root := t.TempDir()
	l := s.library(t, root)
	approveWeight(t, l, ActionUpdateWeights, weightModelID)
	missing := weightGrant{Revision: weightRevision, CommitID: strings.Repeat("d", 32), RetryAt: time.Now().Add(time.Minute)}
	if err := l.weights.saveLocked(weightOtherID, missing); err != nil {
		t.Fatal(err)
	}
	s.check(t, l, false)
	s.expect(t, weightRequest(weightModelID, "apply_staged"))
	if _, g := l.weights.commit(); g.CommitID != missing.CommitID {
		t.Fatalf("unrelated job discarded: %+v", g)
	}
}

func TestWeightUpdateReceiptWriteFailurePreservesJobAndBacksOff(t *testing.T) {
	s := newWeightServer(t)
	l := s.library(t, t.TempDir())
	w := l.weights
	w.load()
	g := weightGrant{Revision: weightRevision, CommitID: strings.Repeat("a", 32)}
	if err := w.saveLocked(weightModelID, g); err != nil {
		t.Fatal(err)
	}
	// A full or unwritable state volume must not trigger a receipt read loop.
	w.path = t.TempDir()
	l.finishWeightJob(weightModelID, g, true, true, "success")
	if _, pending := w.commit(); pending.CommitID != g.CommitID || w.pending(l.now(), false) {
		t.Fatalf("did not retain and defer original receipt: %+v", pending)
	}
}

func (s *weightServer) managedLibrary(t *testing.T) *Library {
	t.Helper()
	root := t.TempDir()
	l := s.library(t, root)
	if err := os.WriteFile(filepath.Join(root, "localmodels", "model_server.py"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	tool := l.currentTool()
	tool.StateDirectory = filepath.Join(root, "state")
	if err := os.MkdirAll(tool.StateDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	l.toolHandle = NewToolHandle(tool)
	l.kitGate <- struct{}{}
	l.kitProcess = &kitProcess{generation: l.toolHandle.Generation(), client: s.client, done: make(chan struct{})}
	<-l.kitGate
	t.Cleanup(func() {
		l.kitGate <- struct{}{}
		l.kitProcess = nil
		<-l.kitGate
	})
	return l
}

func TestWeightUpdateForegroundAdmissionFollowsOnlyTheOriginalJob(t *testing.T) {
	for _, name := range []string{"completed", "settled", "cancelled", "lost stream", "missing", "other model", "replaced"} {
		t.Run(name, func(t *testing.T) {
			s := newWeightServer(t)
			s.status = stagedWeights(t, "idle")
			l := s.managedLibrary(t)
			g := weightGrant{Revision: weightRevision, CommitID: strings.Repeat("a", 32), missingReceipt: name == "missing"}
			id := weightModelID
			if name == "other model" {
				id = weightOtherID
			}
			if err := l.weights.saveLocked(id, g); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			var reads atomic.Int32
			s.actions = []map[string]any{weightRequest(id, "apply_staged")}
			s.onJob = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method != http.MethodGet || r.URL.Path != "/v1/jobs/"+g.CommitID+"/events" {
					t.Errorf("unexpected foreground request: %s %s", r.Method, r.URL.Path)
				}
				reads.Add(1)
				switch name {
				case "cancelled":
					cancel()
					return true
				case "lost stream":
					_, _ = fmt.Fprintln(w, `{"data":{"type":"result","ok":true,"switched":true}}`)
					return true
				case "settled":
					l.finishWeightJob(id, g, true, true, "success")
				case "replaced":
					next := g
					next.CommitID = strings.Repeat("b", 32)
					l.weights.mu.Lock()
					defer l.weights.mu.Unlock()
					if err := l.weights.saveLocked(id, next); err != nil {
						t.Error(err)
					}
				}
				return false
			}
			if admitted := l.awaitWeightAdmission(ctx, weightModelID); admitted != (name == "completed" || name == "settled") {
				t.Errorf("retry permitted=%v", admitted)
			}
			var want int32 = 1
			switch name {
			case "missing", "other model":
				want = 0
			case "lost stream":
				want = 2 // The same receipt is read again after an incomplete stream.
			}
			if reads.Load() != want {
				t.Errorf("reads=%d want %d", reads.Load(), want)
			}
			s.expect(t, weightRequest(id, "apply_staged"))
		})
	}
}

func TestWeightUpdateStagedConsentUsesProjectedCost(t *testing.T) {
	for _, tt := range []struct{ state, cost, action string }{
		{"available", "unmetered", ActionUpdateWeights},
		{"paused", "metered", ActionUpdateWeightsAnyNetwork},
		{"failed", "unknown", ActionUpdateWeightsAnyNetwork},
	} {
		s := newWeightServer(t)
		s.status = stagedWeights(t, "idle")
		l := s.library(t, t.TempDir())
		l.weights.cost, l.weights.observedAt = tt.cost, l.now()
		if tt.state != "available" {
			g := weightGrant{Revision: weightRevision, Staged: true}
			if tt.state == "failed" {
				g.Failures = 3
			}
			if err := l.weights.saveLocked(weightModelID, g); err != nil {
				t.Fatal(err)
			}
		}
		snapshot, err := mapStatus(s.status, l.now())
		if err != nil {
			t.Fatal(err)
		}
		u := l.commit(snapshot, true).Models[0].WeightUpdate
		if u.State != tt.state || u.NetworkCost != tt.cost || u.RemainingDownloadBytes != 0 {
			t.Fatalf("wrong consent offer: %+v", u)
		}
		approveWeight(t, l, tt.action, weightModelID)
		s.check(t, l, false)
		s.expect(t, weightRequest(weightModelID, "apply_staged"))
	}
}

func TestWeightUpdateStartupSelection(t *testing.T) {
	for _, scene := range []string{"only sibling staged", "sibling pending", "stop sibling", "stop", "change selection"} {
		t.Run(scene, func(t *testing.T) {
			s := newWeightServer(t)
			s.status = stagedWeights(t, "idle")
			s.addSibling(t)
			l := s.managedLibrary(t)
			tool := l.currentTool()
			selectModel := func(id string) {
				if err := os.WriteFile(PlanFile(tool.StateDirectory), fmt.Appendf(nil, `{"model_id":%q}`, id), 0600); err != nil {
					t.Error(err)
				}
			}
			selectModel(weightModelID)
			if scene == "only sibling staged" {
				approveWeight(t, l, ActionUpdateWeights, weightOtherID)
			} else {
				approveWeight(t, l, ActionUpdateWeights, weightModelID)
			}
			if scene == "sibling pending" || scene == "stop sibling" {
				if err := WriteResumeLocalModels(tool.StateDirectory, []string{weightModelID, weightOtherID}); err != nil {
					t.Fatal(err)
				}
			}
			if scene == "sibling pending" {
				if err := l.weights.saveLocked(weightOtherID, weightGrant{Revision: weightRevision, CommitID: strings.Repeat("b", 32)}); err != nil {
					t.Fatal(err)
				}
			}
			s.onJob = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method != http.MethodGet {
					return false
				}
				s.mu.Lock()
				action := s.actions[len(s.actions)-1]["action"]
				s.mu.Unlock()
				if action == "restore" {
					if scene == "sibling pending" {
						// Kit consumes busy entries without a live worker.
						if err := ClearResumeLocalModels(tool.StateDirectory); err != nil {
							t.Error(err)
						}
						_, _ = fmt.Fprintf(w, `{"data":{"schema":"localmodels.model-lifecycle/v1","result":{"skipped":[%q]}}}`+"\n"+`{"exit_code":0}`, weightOtherID)
						return true
					}
					_, _ = fmt.Fprintln(w, `{"data":{"schema":"localmodels.model-lifecycle/v1","result":{}}}`+"\n"+`{"exit_code":0}`)
					return true
				}
				switch scene {
				case "stop sibling":
					l.cancelWeightRestore(t.Context(), weightOtherID, time.Now().Add(time.Second))
				case "stop":
					l.cancelWeightRestore(t.Context(), weightModelID, time.Now().Add(time.Second))
				case "change selection":
					selectModel(weightOtherID)
				}
				return false
			}
			if _, err := l.restoreManaged(t.Context(), tool, l.toolHandle.Generation(), RestoreOptions{}, nil, weightModelID); err != nil {
				t.Fatal(err)
			}
			apply := weightRequest(weightModelID, "apply_staged")
			restore := map[string]any{"action": "restore", "fallback": weightModelID}
			switch scene {
			case "only sibling staged":
				s.expect(t, restore)
			case "stop sibling":
				restore["busy"] = []any{weightOtherID}
				s.expect(t, apply, restore)
				if ids, _ := ReadResumeLocalModels(tool.StateDirectory); !reflect.DeepEqual(ids, []string{weightModelID}) {
					t.Fatalf("wrong queue after Stop: %v", ids)
				}
			case "sibling pending":
				restore["busy"] = []any{weightOtherID}
				s.expect(t, apply, restore)
				if ids, _ := ReadResumeLocalModels(tool.StateDirectory); !reflect.DeepEqual(ids, []string{weightOtherID}) {
					t.Fatalf("lost sibling resume: %v", ids)
				}
				l.cancelWeightRestore(t.Context(), weightOtherID, time.Now().Add(time.Second))
				if ids, ok := ReadResumeLocalModels(tool.StateDirectory); !ok || len(ids) > 0 {
					t.Fatalf("sibling Stop lost: %v", ids)
				}
			default:
				s.expect(t, apply)
			}
		})
	}
}

func TestWeightUpdateOwnerStartWithMissingReceipt(t *testing.T) {
	for _, name := range []string{"installed", "kit busy", "force", "unload first", "unmanaged", "target changed", "cancel", "stop", "overlap"} {
		t.Run(name, func(t *testing.T) {
			s := newWeightServer(t)
			s.status = stagedWeights(t, "idle")
			s.response = `{"schema":"localmodels.library-event/v1","event":"result","ok":true}`
			l := s.managedLibrary(t)
			tool := l.currentTool()
			writeModelSourceJSON(t, tool.StateDirectory, map[string]any{"schema": modelSourceSchema, "mode": "local", "runtime": "pi", "runtime_model": "localmodels-library/model"})
			tool.Python = filepath.Join(tool.ModuleDirectory, "localmodels", "model_management.py")
			if err := os.WriteFile(filepath.Join(tool.ModuleDirectory, "localmodels", "model_lifecycle.py"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			l.toolHandle = NewToolHandle(tool)
			g := weightGrant{Revision: weightRevision, CommitID: strings.Repeat("a", 32), Staged: true, missingReceipt: true}
			if err := l.weights.saveLocked(weightModelID, g); err != nil {
				t.Fatal(err)
			}
			action := Action{Name: ActionLoad, Model: weightModelID}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			deadline := time.Now().Add(3 * time.Second)
			var stopped atomic.Bool
			switch name {
			case "force":
				action.Force = true
			case "unload first":
				action.UnloadFirst = []string{weightOtherID}
			case "unmanaged":
				s.status = weightStatus(t, "idle", nil)
			case "target changed":
				s.status = []byte(strings.ReplaceAll(string(s.status), weightRevision, strings.Repeat("b", 64)))
			case "kit busy":
				s.response = `{"schema":"localmodels.library-event/v1","event":"error","code":"JOB_RUNNING","ok":false}`
			case "cancel":
				s.onStatus = cancel
			case "overlap", "stop":
				s.onStatus = func() {
					s.mu.Lock()
					s.onStatus = nil
					s.mu.Unlock()
					if name == "stop" {
						defer stopped.Store(true)
						if ref, ok := l.Act(t.Context(), Action{Name: ActionUnload, Model: weightModelID}, deadline); !ok || ref != nil {
							t.Errorf("Stop: %v %+v", ok, ref)
						}
						return
					}
					if ref, ok := l.Act(ctx, action, deadline); !ok || ref == nil || ref.Code != "JOB_RUNNING" {
						t.Errorf("duplicate Start: %v %+v", ok, ref)
					}
				}
			}
			ref, answered := l.Act(ctx, action, deadline)
			accepted := name == "installed" || name == "overlap"
			if answered != (name != "cancel") || answered && (accepted != (ref == nil) || ref != nil && ref.Code != "JOB_RUNNING") {
				t.Fatalf("Start answered=%v refusal=%+v", answered, ref)
			}
			if name == "stop" {
				waitFor(t, "owner Stop", stopped.Load)
				s.expect(t, map[string]any{"action": "unload", "model": weightModelID})
			} else if accepted || name == "kit busy" {
				s.expect(t, map[string]any{"action": "load", "model": weightModelID})
			} else {
				s.expect(t)
			}
			if l.weights.commits()[weightModelID] != g || l.waitWeightCommit(ctx, weightModelID, deadline) {
				t.Fatal("Start released the pending update")
			}
		})
	}
}

func (s *weightServer) set(status []byte, response string, onJob func(http.ResponseWriter, *http.Request) bool) {
	s.mu.Lock()
	s.status, s.response, s.onJob = status, response, onJob
	s.mu.Unlock()
}

func TestWeightUpdateSupersededUnconfirmedCommitRestoresQueuedSibling(t *testing.T) {
	commitID := strings.Repeat("e", 32)
	for _, scene := range []string{"stop", "change selection", "canceled"} {
		t.Run(scene, func(t *testing.T) {
			s := newWeightServer(t)
			s.status = stagedWeights(t, "idle")
			l := s.managedLibrary(t)
			tool := l.currentTool()
			_ = os.WriteFile(PlanFile(tool.StateDirectory), fmt.Appendf(nil, `{"model_id":%q}`, weightModelID), 0600)
			_ = WriteResumeLocalModels(tool.StateDirectory, []string{weightModelID, weightOtherID})
			_ = l.weights.saveLocked(weightModelID, weightGrant{Revision: weightRevision, CommitID: commitID, Staged: true})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s.actions = []map[string]any{weightRequest(weightModelID, "apply_staged")}
			var once atomic.Bool
			s.onJob = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method != http.MethodGet {
					return false
				}
				if r.URL.Path != "/v1/jobs/"+commitID+"/events" {
					_, _ = fmt.Fprintf(w, `{"data":{"schema":"localmodels.model-lifecycle/v1","result":{"restored":[%q]}}}`+"\n"+`{"exit_code":0}`, weightOtherID)
					return true
				}
				if once.CompareAndSwap(false, true) {
					if scene == "change selection" {
						_ = os.WriteFile(PlanFile(tool.StateDirectory), fmt.Appendf(nil, `{"model_id":%q}`, weightOtherID), 0600)
					} else {
						l.cancelWeightRestore(t.Context(), weightModelID, time.Now().Add(time.Second))
						if scene == "canceled" {
							cancel()
						}
					}
				}
				w.WriteHeader(http.StatusNotFound)
				return true
			}
			res, err := l.restoreManaged(ctx, tool, l.toolHandle.Generation(), RestoreOptions{}, nil, weightModelID)
			if scene == "canceled" {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("canceled err = %v", err)
				}
				s.expect(t, weightRequest(weightModelID, "apply_staged"))
				return
			}
			if ids, ok := ReadResumeLocalModels(tool.StateDirectory); err != nil || !reflect.DeepEqual(res.Restored, []string{weightOtherID}) || !ok || !reflect.DeepEqual(ids, []string{weightOtherID}) {
				t.Fatalf("restore=%+v err=%v queue=%v", res, err, ids)
			}
			s.expect(t, weightRequest(weightModelID, "apply_staged"), map[string]any{"action": "restore", "busy": []any{weightModelID}})
		})
	}
}

func TestWeightUpdateRemoveClearsNonCommitGrantsAndPreservesNewerCommit(t *testing.T) {
	prior, newer := strings.Repeat("a", 32), strings.Repeat("b", 32)
	okEvent := `{"schema":"localmodels.library-event/v1","event":"result","ok":true}`
	for _, tc := range []struct {
		name, inject string
		initial      weightGrant
	}{
		{"approved", "", weightGrant{Revision: weightRevision, Approved: true, Limit: 25096552544}},
		{"failed", "", weightGrant{Revision: weightRevision, Failures: 3}},
		{"paused verification failed", "", weightGrant{Revision: weightRevision, VerificationFailed: true}},
		{"matching commit", "", weightGrant{Revision: weightRevision, CommitID: prior}},
		{"newer commit from approved", newer, weightGrant{Revision: weightRevision, Approved: true, Limit: 25096552544}},
		{"newer commit from prior", newer, weightGrant{Revision: weightRevision, CommitID: prior}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newWeightServer(t)
			s.status = weightStatus(t, "idle", nil)
			l := s.managedLibrary(t)
			tool := l.currentTool()
			tool.Python = filepath.Join(tool.ModuleDirectory, "localmodels", "model_management.py")
			_ = os.WriteFile(filepath.Join(tool.ModuleDirectory, "localmodels", "model_lifecycle.py"), nil, 0600)
			writeModelSourceJSON(t, tool.StateDirectory, map[string]any{"schema": modelSourceSchema, "mode": "local", "runtime": "pi", "runtime_model": "localmodels-library/model"})
			l.toolHandle = NewToolHandle(tool)
			_ = writePrivateJSON(l.weights.path, map[string]weightGrant{weightModelID: tc.initial})
			s.set(s.status, okEvent, func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodPost && r.URL.Path == libraryActions {
					if tc.inject != "" {
						l.weights.mu.Lock()
						_ = l.weights.saveLocked(weightModelID, weightGrant{Revision: weightRevision, CommitID: tc.inject})
						l.weights.mu.Unlock()
					}
					s.set(weightStatus(t, "absent", nil), okEvent, nil)
				}
				return false
			})
			if ref, ok := l.Act(t.Context(), Action{Name: ActionRemove, Model: weightModelID}, time.Now().Add(3*time.Second)); !ok || ref != nil {
				t.Fatalf("ActionRemove ok=%v ref=%+v", ok, ref)
			}
			s.expect(t, map[string]any{"action": "remove", "model": weightModelID})
			s.set(weightStatus(t, "idle", map[string]any{}), "", nil)
			reinstalled := s.library(t, tool.ModuleDirectory)
			if tc.inject != "" {
				if got := reinstalled.weights.commits()[weightModelID].CommitID; got != tc.inject {
					t.Fatalf("commit = %q, want %q", got, tc.inject)
				}
				return
			}
			if u := reinstalled.Snapshot().Models[0].WeightUpdate; u == nil || u.State != "available" || u.VerificationFailed != nil {
				t.Fatalf("reinstalled offer = %+v, want available", u)
			}
			s.check(t, reinstalled, false)
			s.expect(t)
		})
	}
}

func TestWeightUpdateEmptyRuntimeLocalSourceMatchesSelection(t *testing.T) {
	restoreOK := `{"schema":"localmodels.model-lifecycle/v1","result":{"restored":["` + weightModelID + `"]}}`
	s := newWeightServer(t)
	s.status = stagedWeights(t, "idle")
	l := s.managedLibrary(t)
	tool := l.currentTool()
	writeModelSourceJSON(t, tool.StateDirectory, map[string]any{"schema": modelSourceSchema, "mode": "local", "runtime": "pi", "runtime_model": ""})
	_ = os.WriteFile(PlanFile(tool.StateDirectory), fmt.Appendf(nil, `{"model_id":%q}`, weightModelID), 0600)
	_ = WriteResumeLocalModels(tool.StateDirectory, []string{weightModelID, weightOtherID})
	gen := l.toolHandle.Generation()
	intent := &weightRestoreIntent{model: weightModelID, jobID: "original", request: lifecycleRequest{Action: "restore", Fallback: weightModelID}, gen: gen}
	approveWeight(t, l, ActionUpdateWeights, weightModelID)
	s.onJob = func(w http.ResponseWriter, r *http.Request) bool {
		s.mu.Lock()
		ok := r.Method == http.MethodGet && s.actions[len(s.actions)-1]["action"] == "restore"
		s.mu.Unlock()
		if ok {
			_, _ = fmt.Fprintf(w, "{\"data\":%s}\n{\"exit_code\":0}\n", restoreOK)
		}
		return ok
	}
	if res, err := l.restoreManaged(t.Context(), tool, gen, RestoreOptions{}, ReadOverlay(tool.StateDirectory), weightModelID); err != nil || !reflect.DeepEqual(res.Restored, []string{weightModelID}) {
		t.Fatalf("restoreManaged = %+v, err = %v", res, err)
	}
	s.expect(t, weightRequest(weightModelID, "apply_staged"), map[string]any{"action": "restore", "fallback": weightModelID})
	s.set(weightStatus(t, "idle", nil), restoreOK, nil)
	l.weightRestore = intent
	defer l.holdKit()()
	l.resumeWeightRestore(t.Context(), s.client, gen, weightModelID, "original")
	s.expect(t, map[string]any{"action": "restore", "fallback": weightModelID})
	for _, tc := range []struct{ mode, runtime, model, plan string }{
		{"subscription", "claude", "claude-sonnet-4-5", weightModelID},
		{"local", "pi", "localmodels-library/other", weightModelID},
		{"local", "pi", "", weightOtherID},
		{"byok", "pi", "openai/gpt-4o", weightModelID},
	} {
		_ = os.Remove(filepath.Join(tool.StateDirectory, "model-source.json"))
		writeModelSourceJSON(t, tool.StateDirectory, map[string]any{"schema": modelSourceSchema, "mode": tc.mode, "runtime": tc.runtime, "runtime_model": tc.model})
		_ = os.WriteFile(PlanFile(tool.StateDirectory), fmt.Appendf(nil, `{"model_id":%q}`, tc.plan), 0600)
		if intent.matchesSelection(tool.StateDirectory) {
			t.Fatalf("matchesSelection(%+v) = true, want false", tc)
		}
	}
	l.weightRestore = intent
	l.resumeWeightRestore(t.Context(), s.client, gen, weightModelID, "original")
	s.expect(t)
	if ids, _ := ReadResumeLocalModels(tool.StateDirectory); !reflect.DeepEqual(ids, []string{weightOtherID}) {
		t.Fatalf("byok switch resume queue = %v, want [%s]", ids, weightOtherID)
	}
}

func TestWeightUpdateNoRedundantRefreshAndMissingReceiptBackoff(t *testing.T) {
	newClock := func() (func() time.Time, func(time.Duration)) {
		var ns atomic.Int64
		ns.Store(time.Now().UnixNano())
		return func() time.Time { return time.Unix(0, ns.Load()) }, func(d time.Duration) { ns.Add(int64(d)) }
	}
	t.Run("unchanged network cost skips refresh and recovers stale fallback", func(t *testing.T) {
		s := newWeightServer(t)
		s.status = weightStatus(t, "loaded", map[string]any{})
		l := s.library(t, t.TempDir())
		now, advance := newClock()
		l.now = now
		var refreshes atomic.Int32
		l.backgroundRefresh = func() { refreshes.Add(1) }
		cost := "metered"
		l.weights.networkCost = func(context.Context) string { return cost }
		if got := l.sampleNetworkCost(t.Context()); got != "metered" || refreshes.Load() != 1 {
			t.Fatalf("first cost=%q refreshes=%d", got, refreshes.Load())
		}
		for range 3 {
			advance(30 * time.Second)
			l.sampleNetworkCost(t.Context())
		}
		if refreshes.Load() != 1 {
			t.Fatalf("redundant refreshes on unchanged metered cost = %d", refreshes.Load()-1)
		}
		advance(45 * time.Second)
		snap, err := mapStatus(s.status, now())
		if err != nil {
			t.Fatal(err)
		}
		if got := l.commit(snap, true).Models[0].WeightUpdate.NetworkCost; got != "unknown" {
			t.Fatalf("stale projected cost = %q, want unknown", got)
		}
		l.sampleNetworkCost(t.Context())
		if refreshes.Load() != 2 {
			t.Fatalf("stale fallback recovery refreshes = %d, want 2", refreshes.Load())
		}
		cost = "unknown"
		advance(30 * time.Second)
		l.sampleNetworkCost(t.Context())
		for range 3 {
			advance(30 * time.Second)
			l.sampleNetworkCost(t.Context())
		}
		if refreshes.Load() != 3 {
			t.Fatalf("redundant refreshes on unchanged unknown cost: total=%d, want 3", refreshes.Load())
		}
	})
	t.Run("missing receipt backs off and skips unchanged refresh", func(t *testing.T) {
		s := newWeightServer(t)
		s.status = stagedWeights(t, "idle")
		l := s.library(t, t.TempDir())
		now, advance := newClock()
		l.now = now
		var refreshes atomic.Int32
		l.backgroundRefresh = func() { refreshes.Add(1) }
		commitID := strings.Repeat("a", 32)
		if err := l.weights.saveLocked(weightModelID, weightGrant{Revision: weightRevision, CommitID: commitID}); err != nil {
			t.Fatal(err)
		}
		s.actions = []map[string]any{weightRequest(weightModelID, "apply_staged")}
		s.onJob = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/v1/jobs/"+commitID+"/events" {
				w.WriteHeader(http.StatusNotFound)
				return true
			}
			return false
		}
		s.check(t, l, false)
		if refreshes.Load() != 1 {
			t.Fatalf("initial missing receipt refreshes = %d, want 1", refreshes.Load())
		}
		for _, wantDelay := range []time.Duration{30 * time.Second, 60 * time.Second, 120 * time.Second, 240 * time.Second, 300 * time.Second} {
			if got := l.weights.commits()[weightModelID].RetryAt.Sub(now()); got != wantDelay {
				t.Fatalf("backoff = %v, want %v", got, wantDelay)
			}
			advance(wantDelay - time.Second)
			if l.weights.pending(now(), false) {
				t.Fatalf("pending before backoff %v elapsed", wantDelay)
			}
			advance(time.Second)
			s.check(t, l, false)
			if refreshes.Load() != 1 {
				t.Fatalf("unchanged missing receipt triggered refresh at %v: total=%d", wantDelay, refreshes.Load())
			}
		}
		if got := l.weights.commits()[weightModelID].RetryAt.Sub(now()); got != 300*time.Second {
			t.Fatalf("capped backoff = %v, want 5m0s", got)
		}
	})
}

func TestWeightUpdateWindowsProbeConfigAndTransferPollCadence(t *testing.T) {
	for _, tc := range []struct{ root, want string }{
		{`D:\Win`, `D:\Win\System32\WindowsPowerShell\v1.0\powershell.exe`},
		{`C:\Windows\`, `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`},
		{"", `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`},
		{"   ", `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`},
	} {
		if got := windowsPowerShellPath(tc.root); got != tc.want || got == "powershell.exe" {
			t.Fatalf("windowsPowerShellPath(%q) = %q, want %q", tc.root, got, tc.want)
		}
	}
	if networkCostProbeTimeout("windows") < 10*time.Second || networkCostProbeTimeout("linux") != 3*time.Second || networkCostProbeTimeout("darwin") != 3*time.Second {
		t.Fatalf("unexpected probe timeouts: win=%v linux=%v darwin=%v", networkCostProbeTimeout("windows"), networkCostProbeTimeout("linux"), networkCostProbeTimeout("darwin"))
	}
	if transferNetworkPollInterval("windows") < 30*time.Second || transferNetworkPollInterval("linux") < 20*time.Second {
		t.Fatalf("unexpected transfer poll intervals: win=%v linux=%v", transferNetworkPollInterval("windows"), transferNetworkPollInterval("linux"))
	}

	s := newWeightServer(t)
	l := s.library(t, t.TempDir())
	var nowNS atomic.Int64
	nowNS.Store(time.Now().UnixNano())
	l.now = func() time.Time { return time.Unix(0, nowNS.Load()) }
	l.weights.stageTickInterval = 5 * time.Millisecond
	l.weights.transferCostPeriod = 30 * time.Second
	var ticks, probes atomic.Int32
	var metered atomic.Bool
	l.backgroundRefresh = func() { ticks.Add(1) }
	l.weights.networkCost = func(context.Context) string {
		probes.Add(1)
		if metered.Load() {
			return "metered"
		}
		return "unmetered"
	}
	approveWeight(t, l, ActionUpdateWeights, weightModelID)
	started, done := make(chan struct{}), make(chan struct{})
	s.onEvents = func() { close(started); <-done }
	finished := make(chan struct{})
	go func() { defer close(finished); s.check(t, l, false) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		close(done)
		t.Fatal("stage did not start")
	}
	waitFor(t, "early ticks without re-probing", func() bool { return ticks.Load() >= 3 })
	if got := probes.Load(); got != 1 {
		t.Fatalf("network probes before transfer interval elapsed = %d, want 1 (initial only)", got)
	}
	metered.Store(true)
	nowNS.Add(int64(30 * time.Second))
	defer close(done)
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("metered probe did not preempt transfer")
	}
	if probes.Load() < 2 {
		t.Fatalf("probes = %d, want >= 2", probes.Load())
	}
	s.expect(t, weightRequest(weightModelID, "stage_only"), map[string]any{"action": "cancel", "model": weightModelID, "target_revision": weightRevision, "keep_partial": true})
}

func TestWeightUpdateSlowNetworkProbeDoesNotBlockStageTicksOrPreemption(t *testing.T) {
	for _, finishVia := range []string{"busy", "complete"} {
		t.Run(finishVia, func(t *testing.T) {
			s := newWeightServer(t)
			l := s.library(t, t.TempDir())
			var nowNS atomic.Int64
			nowNS.Store(time.Now().UnixNano())
			l.now = func() time.Time { return time.Unix(0, nowNS.Load()) }
			l.weights.stageTickInterval = 5 * time.Millisecond
			l.weights.transferCostPeriod = 30 * time.Second
			var ticks, probes atomic.Int32
			var probeExited atomic.Bool
			l.backgroundRefresh = func() { ticks.Add(1) }
			probeStarted := make(chan struct{})
			l.weights.networkCost = func(ctx context.Context) string {
				if probes.Add(1) == 1 {
					return "unmetered"
				}
				close(probeStarted)
				<-ctx.Done()
				probeExited.Store(true)
				return "unknown"
			}
			approveWeight(t, l, ActionUpdateWeights, weightModelID)
			started, streamDone := make(chan struct{}), make(chan struct{})
			s.onEvents = func() { close(started); <-streamDone }
			finished := make(chan struct{})
			go func() { defer close(finished); s.check(t, l, false) }()
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				close(streamDone)
				t.Fatal("stage did not start")
			}
			nowNS.Add(int64(30 * time.Second))
			select {
			case <-probeStarted:
			case <-time.After(2 * time.Second):
				close(streamDone)
				t.Fatal("slow probe did not start")
			}
			// Progress ticks must continue while the slow probe is blocked.
			before := ticks.Load()
			deadline := time.Now().Add(300 * time.Millisecond)
			for ticks.Load() < before+3 && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			if got := ticks.Load(); got < before+3 {
				l.Close()
				close(streamDone)
				<-finished
				t.Fatalf("stage ticks stalled while slow probe blocked: before=%d after=%d", before, got)
			}
			if finishVia == "busy" {
				// Ticker's own weightBusy check must preempt even while the slow probe is blocked.
				l.toolHandle.Swap(l.currentTool())
				defer close(streamDone)
				select {
				case <-finished:
				case <-time.After(3 * time.Second):
					t.Fatal("busy preemption did not stop transfer while slow probe blocked")
				}
				if !probeExited.Load() {
					t.Fatal("slow probe leaked after busy preemption")
				}
				s.expect(t, weightRequest(weightModelID, "stage_only"), map[string]any{"action": "cancel", "model": weightModelID, "target_revision": weightRevision, "keep_partial": true})
				return
			}
			// Normal download completion must cancel and drain the in-flight probe without clobbering cost.
			close(streamDone)
			<-finished
			if !probeExited.Load() {
				t.Fatal("slow probe leaked after stageWeightJob returned")
			}
			l.weights.mu.Lock()
			cost := l.weights.cost
			l.weights.mu.Unlock()
			if cost != "unmetered" {
				t.Fatalf("canceled probe overwrote cost = %q, want unmetered", cost)
			}
			s.expect(t, weightRequest(weightModelID, "stage_only"))
		})
	}
}
