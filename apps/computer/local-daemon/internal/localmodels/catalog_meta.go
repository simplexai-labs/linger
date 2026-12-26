package localmodels

import (
	"encoding/json"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/kitpolicy"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

// The presentation metadata enums localmodels emits on library-status/v1
// rows. A value outside these sets is dropped rather than forwarded, so a
// newer catalog never fails the snapshot downstream.
var (
	recommendationReasons = []string{
		"polystrata_engine", "high_fidelity_compact_quant", "near_lossless_quant", "hybrid_gpu_ram_offload",
		"fits_low_vram", "smaller_footprint", "long_context", "best_quality_for_hardware", "prefix_cache",
	}
	quantMethods             = []string{"gsq_rco", "unsloth_dynamic", "qat", "mlx", "standard"}
	quantFidelities          = []string{"near_lossless", "high_fidelity_compact", "balanced", "compact", "ultra_compact"}
	offloadModes             = []string{"gpu_resident", "hybrid_gpu_ram", "unified", "cpu"}
	catalogStatuses          = []string{"active", "deprecated", "retired"}
	variantUpdatePolicies    = []string{"optional", "required"}
	variantUpdateReasonCodes = []string{
		"recommended_variant_changed", "variant_deprecated", "variant_retired",
		"engine_incompatible", "format_incompatible",
	}
	variantBenefitCodes = []string{
		"smaller_footprint", "faster_speed", "lower_memory", "longer_context",
		"higher_quality", "better_compatibility",
	}
	variantRequiredReasons = []string{
		"format_incompatible", "engine_incompatible", "variant_retired", "weights_incompatible",
	}
	variantBlockedReasons = []string{
		"no_fitting_replacement", "memory_insufficient", "disk_insufficient",
	}
	variantUpgradeStates = []string{
		"downloading", "paused", "verifying", "waiting_for_idle", "switching", "cleaning_up", "rolled_back", "failed",
	}
	groupIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
)

// maxRecommendationReasons bounds the reasons kept per row, matching the wire maxItems.
const maxRecommendationReasons = 16

// applyCatalogMeta copies the optional presentation metadata of one decoded
// library row onto model, keeping only values the wire contract accepts.
func applyCatalogMeta(model *wire.LocalModel, entry libraryModel, catalog kitpolicy.Catalog) {
	model.FitsNow = rawBool(entry.FitsNow)
	model.BestForHost = rawBool(entry.BestForHost)
	model.BestForTier = rawBool(entry.BestForTier)
	if id := rawString(entry.GroupID); len(id) <= 120 && groupIDPattern.MatchString(id) {
		model.GroupID = id
	}
	model.DisplayName = clip(rawString(entry.DisplayName), 120)
	if rank, ok := rawInteger(entry.SuitabilityRank); ok && rank >= 1 && rank <= maxWireInteger {
		value := uint64(rank)
		model.SuitabilityRank = &value
	}
	model.QuantMethod = rawEnum(entry.QuantMethod, quantMethods)
	if bits, ok := rawNumber(entry.BitsPerWeight); ok && bits > 0 && bits <= 32 {
		model.BitsPerWeight = &bits
	}
	model.QuantFidelity = rawEnum(entry.QuantFidelity, quantFidelities)
	model.EngineDisplayName = catalog.DisplayName(rawString(entry.EngineDisplayName))
	model.OffloadMode = rawEnum(entry.OffloadMode, offloadModes)
	model.RecommendationReasons = rawReasons(entry.RecommendationReasons)
	model.BaselineComparison = rawBaselineComparison(entry.BaselineComparison)
	if score, ok := rawInteger(entry.QualityScore); ok && score >= 0 && score <= 100 {
		value := uint64(score)
		model.QualityScore = &value
	}
	if speed, ok := rawNumber(entry.EstimatedTokensPerSecond); ok && speed > 0 {
		model.EstimatedTokensPerSecond = &speed
	}
}

func rawBool(raw json.RawMessage) *bool {
	var value bool
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil {
		return nil
	}
	return &value
}

func rawString(raw json.RawMessage) string {
	var value string
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return strings.TrimSpace(value)
}

func rawEnum(raw json.RawMessage, allowed []string) string {
	if value := rawString(raw); slices.Contains(allowed, value) {
		return value
	}
	return ""
}

// rawNumber decodes a finite JSON number; null and other types report false.
func rawNumber(raw json.RawMessage) (float64, bool) {
	var value *float64
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil || value == nil {
		return 0, false
	}
	if math.IsNaN(*value) || math.IsInf(*value, 0) {
		return 0, false
	}
	return *value, true
}

// rawInteger decodes a JSON number that holds a whole value in the wire's safe range.
func rawInteger(raw json.RawMessage) (int64, bool) {
	value, ok := rawNumber(raw)
	if !ok || value != math.Trunc(value) || math.Abs(value) > maxWireInteger {
		return 0, false
	}
	return int64(value), true
}

func rawReasons(raw json.RawMessage) []string {
	var values []json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &values) != nil {
		return nil
	}
	reasons := make([]string, 0, min(len(values), maxRecommendationReasons))
	for _, value := range values {
		if reason := rawEnum(value, recommendationReasons); reason != "" && !slices.Contains(reasons, reason) {
			reasons = append(reasons, reason)
			if len(reasons) == maxRecommendationReasons {
				break
			}
		}
	}
	if len(reasons) == 0 {
		return nil
	}
	return reasons
}

func rawBaselineComparison(raw json.RawMessage) *wire.LocalModelBaselineComparison {
	var fields struct {
		ReferenceQuant     json.RawMessage `json:"reference_quant"`
		DownloadSavedBytes json.RawMessage `json:"download_saved_bytes"`
		MemorySavedBytes   json.RawMessage `json:"memory_saved_bytes"`
		ContextDeltaTokens json.RawMessage `json:"context_delta_tokens"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &fields) != nil {
		return nil
	}
	reference := rawString(fields.ReferenceQuant)
	download, downloadOK := rawInteger(fields.DownloadSavedBytes)
	memory, memoryOK := rawInteger(fields.MemorySavedBytes)
	contextDelta, contextOK := rawInteger(fields.ContextDeltaTokens)
	if reference == "" || utf8.RuneCountInString(reference) > 64 || !downloadOK || download < 0 || !memoryOK || memory < 0 || !contextOK {
		return nil
	}
	return &wire.LocalModelBaselineComparison{
		ReferenceQuant:     reference,
		DownloadSavedBytes: uint64(download),
		MemorySavedBytes:   uint64(memory),
		ContextDeltaTokens: contextDelta,
	}
}

func rawNonNegCounter(raw json.RawMessage) *uint64 {
	n, ok := rawInteger(raw)
	if !ok || n < 0 {
		return nil
	}
	v := uint64(n)
	return &v
}

func applySlotVariantMeta(model *wire.LocalModel, entry libraryModel) {
	if id := rawString(entry.SlotID); len(id) <= 120 && groupIDPattern.MatchString(id) {
		model.SlotID = id
	}
	model.CatalogStatus = rawEnum(entry.CatalogStatus, catalogStatuses)
	model.DownloadPaused = rawBool(entry.DownloadPaused)
	model.ResumableBytes = rawNonNegCounter(entry.ResumableBytes)
	model.VariantUpdate = sanitizeVariantUpdate(entry.VariantUpdate, model.State)
}

func sanitizeVariantUpdate(raw json.RawMessage, state string) *wire.LocalModelVariantUpdate {
	if state == "absent" || len(raw) == 0 {
		return nil
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" || trimmed[0] != '{' {
		return nil
	}
	var parsed struct {
		Available            json.RawMessage   `json:"available"`
		Policy               json.RawMessage   `json:"policy"`
		ReasonCode           json.RawMessage   `json:"reason_code"`
		TargetModelID        json.RawMessage   `json:"target_model_id"`
		BenefitCodes         []json.RawMessage `json:"benefit_codes"`
		RequiredReason       json.RawMessage   `json:"required_reason"`
		DownloadBytes        json.RawMessage   `json:"download_bytes"`
		ReusedBytes          json.RawMessage   `json:"reused_bytes"`
		CoexistDiskNeedBytes json.RawMessage   `json:"coexist_disk_need_bytes"`
		ReplaceDiskNeedBytes json.RawMessage   `json:"replace_disk_need_bytes"`
		ReclaimableOldBytes  json.RawMessage   `json:"reclaimable_old_bytes"`
		DiskFreeBytes        json.RawMessage   `json:"disk_free_bytes"`
		DiskFitsCoexist      json.RawMessage   `json:"disk_fits_coexist"`
		DiskFitsReplace      json.RawMessage   `json:"disk_fits_replace"`
		ResumableBytes       json.RawMessage   `json:"resumable_bytes"`
		Paused               json.RawMessage   `json:"paused"`
		StagedReady          json.RawMessage   `json:"staged_ready"`
		BlockedReason        json.RawMessage   `json:"blocked_reason"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil
	}
	avail := rawBool(parsed.Available)
	if avail == nil {
		return nil
	}
	policy := rawEnum(parsed.Policy, variantUpdatePolicies)
	if policy == "" {
		policy = "optional"
	}
	update := &wire.LocalModelVariantUpdate{
		Available:            *avail,
		Policy:               policy,
		ReasonCode:           rawEnum(parsed.ReasonCode, variantUpdateReasonCodes),
		RequiredReason:       rawEnum(parsed.RequiredReason, variantRequiredReasons),
		DownloadBytes:        rawNonNegCounter(parsed.DownloadBytes),
		ReusedBytes:          rawNonNegCounter(parsed.ReusedBytes),
		CoexistDiskNeedBytes: rawNonNegCounter(parsed.CoexistDiskNeedBytes),
		ReplaceDiskNeedBytes: rawNonNegCounter(parsed.ReplaceDiskNeedBytes),
		ReclaimableOldBytes:  rawNonNegCounter(parsed.ReclaimableOldBytes),
		DiskFreeBytes:        rawNonNegCounter(parsed.DiskFreeBytes),
		DiskFitsCoexist:      rawBool(parsed.DiskFitsCoexist),
		DiskFitsReplace:      rawBool(parsed.DiskFitsReplace),
		ResumableBytes:       rawNonNegCounter(parsed.ResumableBytes),
		Paused:               rawBool(parsed.Paused),
		StagedReady:          rawBool(parsed.StagedReady),
		BlockedReason:        rawEnum(parsed.BlockedReason, variantBlockedReasons),
	}
	if target := rawString(parsed.TargetModelID); ValidModelID(target) {
		update.TargetModelID = target
	}
	if len(parsed.BenefitCodes) > 0 {
		codes := make([]string, 0, min(len(parsed.BenefitCodes), 16))
		for _, item := range parsed.BenefitCodes {
			if code := rawEnum(item, variantBenefitCodes); code != "" && !slices.Contains(codes, code) {
				codes = append(codes, code)
				if len(codes) == 16 {
					break
				}
			}
		}
		if len(codes) > 0 {
			update.BenefitCodes = codes
		}
	}
	return update
}

func sanitizeSlots(rawSlots []json.RawMessage) []wire.LocalModelSlot {
	if len(rawSlots) == 0 {
		return nil
	}
	slots := make([]wire.LocalModelSlot, 0, min(len(rawSlots), 256))
	seen := make(map[string]struct{}, len(rawSlots))
	for _, rawSlot := range rawSlots {
		if len(slots) >= 256 {
			break
		}
		var parsed struct {
			SlotID               json.RawMessage   `json:"slot_id"`
			DisplayName          json.RawMessage   `json:"display_name"`
			RecommendedVariantID json.RawMessage   `json:"recommended_variant_id"`
			ActiveVariantID      json.RawMessage   `json:"active_variant_id"`
			InstalledVariantIDs  []json.RawMessage `json:"installed_variant_ids"`
			State                json.RawMessage   `json:"state"`
			VariantUpdate        json.RawMessage   `json:"variant_update"`
		}
		if err := json.Unmarshal(rawSlot, &parsed); err != nil {
			continue
		}
		slotID := rawString(parsed.SlotID)
		if len(slotID) == 0 || len(slotID) > 120 || !groupIDPattern.MatchString(slotID) {
			continue
		}
		if _, dup := seen[slotID]; dup {
			continue
		}
		displayName := clip(rawString(parsed.DisplayName), 120)
		if displayName == "" {
			displayName = slotID
		}
		state := rawEnum(parsed.State, modelStates)
		if state == "" {
			state = "absent"
		}
		slot := wire.LocalModelSlot{
			SlotID:        slotID,
			DisplayName:   displayName,
			State:         state,
			VariantUpdate: sanitizeVariantUpdate(parsed.VariantUpdate, state),
		}
		if rec := rawString(parsed.RecommendedVariantID); ValidModelID(rec) {
			slot.RecommendedVariantID = rec
		}
		if active := rawString(parsed.ActiveVariantID); ValidModelID(active) {
			slot.ActiveVariantID = active
		}
		if len(parsed.InstalledVariantIDs) > 0 {
			installed := make([]string, 0, min(len(parsed.InstalledVariantIDs), 64))
			for _, rawID := range parsed.InstalledVariantIDs {
				if id := rawString(rawID); ValidModelID(id) && !slices.Contains(installed, id) {
					installed = append(installed, id)
					if len(installed) == 64 {
						break
					}
				}
			}
			if len(installed) > 0 {
				slot.InstalledVariantIDs = installed
			}
		}
		seen[slotID] = struct{}{}
		slots = append(slots, slot)
	}
	if len(slots) == 0 {
		return nil
	}
	return slots
}
