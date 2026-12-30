package localmodels

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/process"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

// The optional v1 offer is Kit's assertion that the installed files are
// managed, unpinned and eligible. Never derive it from names, files or versions.
func weightOffer(raw json.RawMessage, model wire.LocalModel) *wire.LocalModelWeightUpdate {
	if len(raw) == 0 || (model.State != "idle" && model.State != "loaded") {
		return nil
	}
	var v struct {
		Schema    int             `json:"schema_version"`
		Available bool            `json:"available"`
		Model     string          `json:"target_model_id"`
		Revision  string          `json:"target_revision"`
		Total     *uint64         `json:"download_bytes"`
		Remaining *uint64         `json:"remaining_download_bytes"`
		Need      *uint64         `json:"coexist_disk_need_bytes"`
		Free      *uint64         `json:"disk_free_bytes"`
		Fits      *bool           `json:"disk_fits_coexist"`
		Staged    *bool           `json:"staged_ready"`
		Active    *bool           `json:"in_progress"`
		Paused    *bool           `json:"paused"`
		Blocked   json.RawMessage `json:"blocked_reason"`
		Reused    *uint64         `json:"reused_bytes"`
		Resumable *uint64         `json:"resumable_bytes"`
	}
	var blocked string
	if json.Unmarshal(raw, &v) != nil || json.Unmarshal(v.Blocked, &blocked) != nil || v.Schema != 1 || !v.Available || v.Model != model.ID || !kitHex64Pattern.MatchString(v.Revision) ||
		v.Total == nil || v.Remaining == nil || *v.Remaining > *v.Total || *v.Total > 1<<53-1 || v.Staged == nil || v.Active == nil || v.Paused == nil ||
		v.Reused == nil || v.Resumable == nil || *v.Resumable > *v.Total-*v.Remaining ||
		v.Need == nil || v.Free == nil || v.Fits == nil || (*v.Staged && *v.Remaining != 0) {
		return nil
	}
	state := "available"
	switch {
	case *v.Active:
		state = "downloading"
	case !*v.Fits || *v.Free < *v.Need || blocked == "disk_insufficient":
		state = "disk_insufficient"
	case blocked != "":
		state = "blocked"
	case *v.Staged:
		state = "staged"
	case *v.Paused:
		state = "paused"
	}
	return &wire.LocalModelWeightUpdate{TargetRevision: v.Revision, RemainingDownloadBytes: *v.Remaining, State: state}
}

// A grant is local to this Computer and one target. Any-network exceptions
// last only for this process. An interrupted commit requires reconciliation
// before a retry so a rolled-back target cannot cycle on every startup.
type weightGrant struct {
	Revision           string    `json:"revision"`
	Approved           bool      `json:"approved"`
	Limit              uint64    `json:"remaining_bytes"`
	Staging            bool      `json:"staging,omitempty"`
	Staged             bool      `json:"staged,omitempty"`
	CommitID           string    `json:"commit_id,omitempty"`
	Failures           int       `json:"failures,omitempty"`
	RetryAt            time.Time `json:"retry_at,omitzero"`
	VerificationFailed bool      `json:"verification_failed,omitempty"`
	missingReceipt     bool
	missingPolls       int
	awaitingRow        bool
	anyNetwork         bool
	phase              string
}

type weightUpdates struct {
	path               string
	once               sync.Once
	mu                 sync.Mutex
	grants             map[string]weightGrant
	wake               chan struct{}
	observe            chan struct{}
	networkCost        func(context.Context) string
	cost               string
	observedAt         time.Time
	staleProjected     bool
	stageTickInterval  time.Duration
	transferCostPeriod time.Duration
}

func newWeightUpdates(path string, helper func() string) *weightUpdates {
	if path == "" {
		return nil
	}
	return &weightUpdates{
		path: path, wake: make(chan struct{}, 1), observe: make(chan struct{}, 1),
		networkCost: func(ctx context.Context) string { return probeNetworkCost(ctx, helper) },
		grants:      make(map[string]weightGrant),
	}
}

func (w *weightUpdates) load() {
	w.once.Do(func() {
		data, err := privatefs.ReadFile(w.path, 1<<20)
		var grants map[string]weightGrant
		if err != nil || json.Unmarshal(data, &grants) != nil {
			return
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		for id, g := range grants {
			if g.CommitID != "" {
				if _, err := hex.DecodeString(g.CommitID); len(g.CommitID) != 32 || err != nil {
					continue
				}
			}
			if ValidModelID(id) && kitHex64Pattern.MatchString(g.Revision) && g.Failures >= 0 && g.Failures <= 3 {
				w.grants[id] = g
			}
		}
	})
}

func (w *weightUpdates) saveLocked(id string, grant weightGrant) error {
	next := maps.Clone(w.grants)
	if grant.Revision == "" {
		delete(next, id)
	} else {
		next[id] = grant
	}
	if err := writePrivateJSON(w.path, next); err != nil {
		return err
	}
	w.grants = next
	return nil
}

func (l *Library) projectWeights(snapshot *wire.LocalModelsSnapshot) {
	hasOffers := slices.ContainsFunc(snapshot.Models, func(m wire.LocalModel) bool { return m.WeightUpdate != nil })
	w := l.weights
	if w == nil || hasOffers && !l.currentTool().hasManagement() {
		for i := range snapshot.Models {
			snapshot.Models[i].WeightUpdate = nil
		}
		return
	}
	if hasOffers {
		w.load()
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for i := range snapshot.Models {
		model := &snapshot.Models[i]
		g, ok := w.grants[model.ID]
		if g.awaitingRow && snapshot.Available && (model.State == "idle" || model.State == "loaded") {
			// A transiently missing row cannot retire a submitted job.
			// Resume reconciliation when the deployment is visible again.
			g.awaitingRow, g.RetryAt, g.missingPolls = false, time.Time{}, 0
			w.grants[model.ID] = g
			w.signal()
		}
		u := model.WeightUpdate
		if u == nil {
			continue
		}
		switch {
		case !ok || g.Revision != u.TargetRevision:
			if u.State == "downloading" {
				model.WeightUpdate = nil
				continue
			} else if u.State == "staged" {
				u.State = "available"
			}
		case g.missingReceipt:
			u.State = "blocked"
		case g.CommitID != "":
			u.State = "applying"
		case u.State == "disk_insufficient" || u.State == "blocked":
			if g.Approved {
				u.CanPause = &g.Approved
			}
		case g.Failures >= 3:
			u.State = "failed"
		case !g.Approved || u.RemainingDownloadBytes > g.Limit:
			u.State = "paused"
			if g.VerificationFailed {
				u.VerificationFailed = &g.VerificationFailed
			}
		case u.State == "staged" || u.State == "downloading":
			continue
		case g.phase != "":
			u.State = g.phase
		case g.Failures > 0:
			u.State = "retrying"
		default:
			u.State = "queued"
		}
		if u.State == "available" || u.State == "paused" || u.State == "failed" || u.State == "waiting_for_network" {
			// Cost is advisory in the UI. A transfer always samples again.
			if age := l.now().Sub(w.observedAt); w.cost != "" && age >= 0 && age < 30*time.Second {
				u.NetworkCost = w.cost
			} else {
				u.NetworkCost = "unknown"
				w.staleProjected = true
				select {
				case w.observe <- struct{}{}:
				default:
				}
			}
		}
	}
}

func (l *Library) changeWeightGrant(action Action) *wire.LocalModelActionRefusal {
	invalid := &wire.LocalModelActionRefusal{Code: "INVALID_STATE"}
	w := l.weights
	if w == nil || !l.currentTool().hasManagement() || !kitHex64Pattern.MatchString(action.TargetRevision) {
		return invalid
	}
	w.load()
	l.mu.Lock()
	model := l.rowLocked(func(m wire.LocalModel) bool { return m.ID == action.Model })
	if model == nil || model.WeightUpdate == nil || model.WeightUpdate.TargetRevision != action.TargetRevision || l.closed || l.stoppingCount != 0 {
		l.mu.Unlock()
		return invalid
	}
	state, limit := model.WeightUpdate.State, model.WeightUpdate.RemainingDownloadBytes
	cost := model.WeightUpdate.NetworkCost
	l.mu.Unlock()
	// A partial file can disappear between rendering the offer and clicking
	// Resume. The newest snapshot must still fit the owner's visible budget.
	if action.Name != ActionPauseWeights && (action.ApprovedDownloadBytes == nil || limit > *action.ApprovedDownloadBytes) {
		return invalid
	}
	w.mu.Lock()
	old := w.grants[action.Model]
	direct := (state == "available" || state == "failed" || state == "paused") && (cost == "metered" || cost == "unknown")
	waiting := old.Approved && old.Revision == action.TargetRevision && old.phase == "waiting_for_network"
	if old.CommitID != "" || (action.Name == ActionPauseWeights && old.Revision != action.TargetRevision) ||
		(action.Name == ActionUpdateWeightsAnyNetwork && !direct && !waiting) ||
		(action.Name != ActionPauseWeights && (state == "blocked" || state == "disk_insufficient")) {
		w.mu.Unlock()
		return invalid
	}
	g := weightGrant{Revision: action.TargetRevision, Limit: limit, Approved: action.Name != ActionPauseWeights, anyNetwork: action.Name == ActionUpdateWeightsAnyNetwork}
	if old.Revision == g.Revision {
		g.Staging = old.Staging
		if g.Approved && g.Staging {
			// Keep ownership of any orphan until a fresh status arrives,
			// but distinguish a new approval from an interrupted attempt.
			g.phase = "queued"
		}
		if g.Approved && old.Approved && !g.anyNetwork && state != "failed" && limit <= old.Limit {
			g = old
		}
	}
	err := w.saveLocked(action.Model, g)
	w.mu.Unlock()
	if err != nil {
		return &wire.LocalModelActionRefusal{Code: CodeToolFailed}
	}
	if !g.Approved {
		l.mu.Lock()
		if l.weightModel == action.Model && l.weightRevision == action.TargetRevision && l.weightCancel != nil {
			l.weightCancel()
		}
		l.mu.Unlock()
	}
	l.RefreshAsync()
	w.signal()
	return nil
}

func (w *weightUpdates) signal() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Never use the UI hint as permission. Every default transfer checks the
// current path before starting and while running, including a zero-byte plan
// without a verified receipt, which Kit may still need to fetch.
func (l *Library) sampleNetworkCost(ctx context.Context) string {
	w := l.weights
	cost := w.networkCost(ctx)
	if ctx.Err() != nil {
		return "unknown"
	}
	w.mu.Lock()
	shown := w.cost
	if shown == "" || w.staleProjected {
		shown = "unknown"
	}
	w.cost, w.observedAt, w.staleProjected = cost, l.now(), false
	w.mu.Unlock()
	if shown != cost {
		l.scheduleBackgroundRefresh()
	}
	return cost
}

func parseNetworkCost(platform, value string) string {
	switch platform {
	case "linux":
		// NM_METERED_YES and NM_METERED_NO are explicit. Both guesses
		// (3 and 4), including guessed Wi-Fi, remain unknown.
		switch value {
		case "u 1":
			return "metered"
		case "u 2":
			return "unmetered"
		}
	case "windows", "darwin":
		if value == "metered" || value == "unmetered" {
			return value
		}
	}
	return "unknown"
}

func windowsPowerShellPath(systemRoot string) string {
	root := strings.TrimRight(strings.TrimSpace(systemRoot), `\/`)
	if root == "" {
		root = `C:\Windows`
	}
	return root + `\System32\WindowsPowerShell\v1.0\powershell.exe`
}

func networkCostProbeTimeout(goos string) time.Duration {
	if goos == "windows" {
		return 10 * time.Second
	}
	return 3 * time.Second
}

func transferNetworkPollInterval(goos string) time.Duration {
	if goos == "windows" {
		return 30 * time.Second
	}
	return 20 * time.Second
}

func probeNetworkCost(ctx context.Context, helper func() string) string {
	ctx, cancel := context.WithTimeout(ctx, networkCostProbeTimeout(runtime.GOOS))
	defer cancel()
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		if helper == nil {
			return "unknown"
		}
		path := helper()
		if path == "" {
			return "unknown"
		}
		cmd = exec.CommandContext(ctx, path, "--model-network-cost")
	case "linux":
		cmd = exec.CommandContext(ctx, "/usr/bin/busctl", "--system", "get-property", "org.freedesktop.NetworkManager", "/org/freedesktop/NetworkManager", "org.freedesktop.NetworkManager", "Metered")
	case "windows":
		cmd = exec.CommandContext(ctx, windowsPowerShellPath(os.Getenv("SystemRoot")), "-NoProfile", "-NonInteractive", "-Command", `$p=[Windows.Networking.Connectivity.NetworkInformation,Windows.Networking.Connectivity,ContentType=WindowsRuntime]::GetInternetConnectionProfile(); if($p){$c=$p.GetConnectionCost();if($c.Roaming -or $c.ApproachingDataLimit -or $c.OverDataLimit -or $c.BackgroundDataUsageRestricted -or [int]$c.NetworkCostType -in 2,3){'metered'}elseif([int]$c.NetworkCostType -eq 1){'unmetered'}}`)
	default:
		return "unknown"
	}
	process.HideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return "unknown"
	}
	return parseNetworkCost(runtime.GOOS, strings.TrimSpace(string(out)))
}
