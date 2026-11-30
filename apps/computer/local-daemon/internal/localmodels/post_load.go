package localmodels

import (
	"context"
	"log/slog"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

// PrefixWarmupTarget identifies a loaded local model eligible for post-load
// static system-prompt prefix warm-up and KV pinning.
type PrefixWarmupTarget struct {
	ModelID         string
	PiModel         string
	Engine          string
	EngineLabel     string
	Pool            string
	ContextTokens   uint64
	EndpointBaseURL string
}

type prefixWarmupFingerprint struct {
	ModelID         string
	PiModel         string
	Engine          string
	EngineLabel     string
	Pool            string
	ContextTokens   uint64
	EndpointBaseURL string
	ToolVersion     string
}

type activePostLoad struct {
	warmupFP        prefixWarmupFingerprint
	probeFP         probeFingerprint
	hasWarmupTarget bool
	hasProbeTarget  bool
	overlaysLoading bool
	cancel          context.CancelFunc
}

type postLoadJob struct {
	modelID      string
	needsWarmup  bool
	warmupTarget PrefixWarmupTarget
	warmupFP     prefixWarmupFingerprint
	needsProbe   bool
	baseURL      string
	configured   uint64
	probeFP      probeFingerprint
}

func isPolyStrataEngine(engine string) bool {
	return engine == "polystrata" || engine == "strata"
}

func prefixWarmupFingerprintFor(toolVersion string, target PrefixWarmupTarget) prefixWarmupFingerprint {
	return prefixWarmupFingerprint{
		ModelID:         target.ModelID,
		PiModel:         target.PiModel,
		Engine:          target.Engine,
		EngineLabel:     target.EngineLabel,
		Pool:            target.Pool,
		ContextTokens:   target.ContextTokens,
		EndpointBaseURL: target.EndpointBaseURL,
		ToolVersion:     toolVersion,
	}
}

// reconcilePostLoad applies cached concurrency probe results and coordinates
// sequential post-load calibration (prefix warm-up first, then concurrency
// probe) under one lifecycle per loaded model. When concurrency probing is
// needed, it overlays state="loading" and concurrency_probing=true until the
// calibration finishes.
func (l *Library) reconcilePostLoad(snapshot *wire.LocalModelsSnapshot) {
	if !snapshot.Available {
		return
	}
	type candidate struct {
		index           int
		hasWarmupTarget bool
		warmupTarget    PrefixWarmupTarget
		warmupFP        prefixWarmupFingerprint
		hasProbeTarget  bool
		baseURL         string
		configured      uint64
		probeFP         probeFingerprint
	}
	desired := make(map[string]candidate)
	loadedWarmupFPs := make(map[string]prefixWarmupFingerprint)
	loadedProbeFPs := make(map[string]probeFingerprint)

	for i := range snapshot.Models {
		model := &snapshot.Models[i]
		model.ConcurrencyProbing = nil
		if model.State != "loaded" {
			continue
		}

		item := candidate{index: i}
		if l.warmupPrefix != nil && isPolyStrataEngine(model.Engine) && model.PiModel != "" {
			endpointURL := ""
			if model.Endpoint != nil {
				endpointURL = model.Endpoint.BaseURL
			}
			item.hasWarmupTarget = true
			item.warmupTarget = PrefixWarmupTarget{
				ModelID:         model.ID,
				PiModel:         model.PiModel,
				Engine:          model.Engine,
				EngineLabel:     model.EngineLabel,
				Pool:            model.Pool,
				ContextTokens:   model.ContextTokens,
				EndpointBaseURL: endpointURL,
			}
			item.warmupFP = prefixWarmupFingerprintFor(snapshot.ToolVersion, item.warmupTarget)
			loadedWarmupFPs[model.ID] = item.warmupFP
		}

		if l.prober != nil && model.Concurrency != nil && *model.Concurrency > 1 {
			fp := probeFingerprintFor(snapshot.ToolVersion, *model)
			if detected, ok := l.prober.cache.get(fp); ok {
				d := min(detected, *model.Concurrency)
				model.Concurrency = &d
			} else {
				loadedProbeFPs[model.ID] = fp
				if model.Endpoint == nil {
					slog.Warn("local_models.concurrency_probe_skipped", "model", model.ID, "reason", "missing_endpoint")
					model.Concurrency = nil
				} else if baseURL, ok := parseLoopbackBaseURL(model.Endpoint.BaseURL); !ok {
					slog.Warn("local_models.concurrency_probe_skipped", "model", model.ID, "reason", "non_loopback_endpoint")
					model.Concurrency = nil
				} else {
					item.hasProbeTarget = true
					item.baseURL = baseURL
					item.configured = *model.Concurrency
					item.probeFP = fp
				}
			}
		}

		if item.hasWarmupTarget || item.hasProbeTarget {
			desired[model.ID] = item
		}
	}

	l.mu.Lock()
	for id, fp := range l.probeUnknown {
		if currentFP, ok := loadedProbeFPs[id]; !ok || currentFP != fp {
			delete(l.probeUnknown, id)
		}
	}
	for id, fp := range l.prefixWarmed {
		if currentFP, ok := loadedWarmupFPs[id]; !ok || currentFP != fp {
			delete(l.prefixWarmed, id)
		}
	}

	needsWarmupMap := make(map[string]bool, len(desired))
	needsProbeMap := make(map[string]bool, len(desired))
	for id, item := range desired {
		needsWarmup := item.hasWarmupTarget && l.prefixWarmed[id] != item.warmupFP
		needsProbe := item.hasProbeTarget
		if needsProbe {
			if unknownFP, marked := l.probeUnknown[id]; marked && unknownFP == item.probeFP {
				snapshot.Models[item.index].Concurrency = nil
				needsProbe = false
			}
		}
		needsWarmupMap[id] = needsWarmup
		needsProbeMap[id] = needsProbe
	}

	// Keep an in-flight job running when Stage 1 finishes and records
	// prefixWarmed while Stage 2 continues; cancel only on target changes or
	// when a pending loading-overlay probe is no longer needed.
	for id, active := range l.postLoads {
		item, ok := desired[id]
		if !ok ||
			active.hasWarmupTarget != item.hasWarmupTarget ||
			active.hasProbeTarget != item.hasProbeTarget ||
			active.warmupFP != item.warmupFP ||
			active.probeFP != item.probeFP ||
			(active.overlaysLoading && !needsProbeMap[id]) {
			active.cancel()
			delete(l.postLoads, id)
		}
	}

	for id, item := range desired {
		model := &snapshot.Models[item.index]
		needsWarmup := needsWarmupMap[id]
		needsProbe := needsProbeMap[id]
		if active, running := l.postLoads[id]; running {
			if active.overlaysLoading {
				probing := true
				model.State = "loading"
				model.ConcurrencyProbing = &probing
				model.Endpoint = nil
				model.Concurrency = nil
			}
			continue
		}
		if !needsWarmup && !needsProbe {
			continue
		}
		if l.closed || l.ctx.Err() != nil {
			continue
		}
		overlaysLoading := needsProbe
		l.wg.Add(1)
		postCtx, postCancel := context.WithCancel(l.ctx)
		active := &activePostLoad{
			warmupFP:        item.warmupFP,
			probeFP:         item.probeFP,
			hasWarmupTarget: item.hasWarmupTarget,
			hasProbeTarget:  item.hasProbeTarget,
			overlaysLoading: overlaysLoading,
			cancel:          postCancel,
		}
		l.postLoads[id] = active
		job := postLoadJob{
			modelID:      id,
			needsWarmup:  needsWarmup,
			warmupTarget: item.warmupTarget,
			warmupFP:     item.warmupFP,
			needsProbe:   needsProbe,
			baseURL:      item.baseURL,
			configured:   item.configured,
			probeFP:      item.probeFP,
		}
		go l.runPostLoad(postCtx, active, job)
		if overlaysLoading {
			probing := true
			model.State = "loading"
			model.ConcurrencyProbing = &probing
			model.Endpoint = nil
			model.Concurrency = nil
		}
	}
	l.mu.Unlock()
}

func (l *Library) runPostLoad(ctx context.Context, active *activePostLoad, job postLoadJob) {
	defer l.wg.Done()
	defer active.cancel()

	if job.needsWarmup {
		done, err := l.warmupPrefix(ctx, job.warmupTarget)
		if ctx.Err() != nil {
			l.mu.Lock()
			if l.postLoads[job.modelID] == active {
				delete(l.postLoads, job.modelID)
			}
			l.mu.Unlock()
			return
		}
		l.mu.Lock()
		if l.postLoads[job.modelID] == active && !l.closed && (done || err != nil) {
			l.prefixWarmed[job.modelID] = job.warmupFP
		}
		l.mu.Unlock()
		if err != nil {
			slog.Warn("local_models.prefix_warmup_failed", "model", job.modelID, "pi_model", job.warmupTarget.PiModel, "error", err)
		} else if done {
			slog.Info("local_models.prefix_warmed", "model", job.modelID, "pi_model", job.warmupTarget.PiModel)
		}
	}

	if job.needsProbe {
		detected, measured := l.prober.probe(ctx, job.modelID, job.baseURL, job.configured)
		if ctx.Err() != nil {
			l.mu.Lock()
			if l.postLoads[job.modelID] == active {
				delete(l.postLoads, job.modelID)
			}
			l.mu.Unlock()
			return
		}
		if measured {
			l.prober.cache.put(job.probeFP, detected, l.now())
		}

		l.mu.Lock()
		stillCurrent := l.postLoads[job.modelID] == active
		if stillCurrent {
			delete(l.postLoads, job.modelID)
			if measured {
				delete(l.probeUnknown, job.modelID)
			} else {
				l.probeUnknown[job.modelID] = job.probeFP
			}
		}
		closed := l.closed
		l.mu.Unlock()

		if stillCurrent && !closed && l.ctx.Err() == nil {
			if measured {
				slog.Info("local_models.concurrency_probed", "model", job.modelID, "configured", job.configured, "detected", detected)
			} else {
				slog.Info("local_models.concurrency_probe_unmeasured", "model", job.modelID, "configured", job.configured)
			}
			l.Refresh(l.ctx)
		}
		return
	}

	l.mu.Lock()
	if l.postLoads[job.modelID] == active {
		delete(l.postLoads, job.modelID)
	}
	l.mu.Unlock()
}

func (l *Library) cancelPostLoad(modelID string) bool {
	if modelID == "" {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.cancelPostLoadLocked(modelID)
}

func (l *Library) cancelPostLoadLocked(modelID string) bool {
	if modelID == "" {
		return false
	}
	delete(l.probeUnknown, modelID)
	delete(l.prefixWarmed, modelID)
	active, ok := l.postLoads[modelID]
	if !ok {
		return false
	}
	active.cancel()
	delete(l.postLoads, modelID)
	return active.overlaysLoading
}

func (l *Library) cancelAllPostLoads() {
	l.mu.Lock()
	l.cancelAllPostLoadsLocked()
	l.mu.Unlock()
}

func (l *Library) cancelAllPostLoadsLocked() {
	for id, active := range l.postLoads {
		active.cancel()
		delete(l.postLoads, id)
	}
	clear(l.probeUnknown)
	clear(l.prefixWarmed)
}
