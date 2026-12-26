package localmodels

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

// switchEvent is one NDJSON line emitted by `localmodels library switch --jsonl`.
type switchEvent struct {
	Schema              string   `json:"schema"`
	Type                string   `json:"type"`
	Event               string   `json:"event"`
	Phase               string   `json:"phase"`
	FromModel           string   `json:"from_model"`
	ToModel             string   `json:"to_model"`
	DoneBytes           *float64 `json:"done_bytes"`
	Done                *float64 `json:"done"`
	TotalBytes          *float64 `json:"total_bytes"`
	Total               *float64 `json:"total"`
	Percent             *float64 `json:"percent"`
	BytesPerSec         *float64 `json:"bytes_per_sec"`
	BytesPerSecond      *float64 `json:"bytes_per_second"`
	Source              string   `json:"source"`
	OK                  *bool    `json:"ok"`
	Staged              *bool    `json:"staged"`
	Switched            *bool    `json:"switched"`
	RemovedOld          *bool    `json:"removed_old"`
	SpaceSaver          *bool    `json:"space_saver"`
	ReusedBytes         *float64 `json:"reused_bytes"`
	ReclaimedBytes      *float64 `json:"reclaimed_bytes"`
	Code                string   `json:"code"`
	ErrorCode           string   `json:"error_code"`
	Message             string   `json:"message"`
	Detail              string   `json:"detail"`
	RolledBack          *bool    `json:"rolled_back"`
	OldIntact           *bool    `json:"old_intact"`
	NeedBytes           *float64 `json:"need_bytes"`
	HaveBytes           *float64 `json:"have_bytes"`
	FreeBytes           *float64 `json:"free_bytes"`
	SpaceSaverPossible  *bool    `json:"space_saver_possible"`
	SpaceSaverNeedBytes *float64 `json:"space_saver_need_bytes"`
	ReclaimableOldBytes *float64 `json:"reclaimable_old_bytes"`
}

func parseSwitchEvent(line []byte) (switchEvent, bool) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return switchEvent{}, false
	}
	var event switchEvent
	if err := json.Unmarshal(trimmed, &event); err != nil {
		return switchEvent{}, false
	}
	switch event.kind() {
	case "phase", "progress", "result", "error":
		return event, true
	default:
		return switchEvent{}, false
	}
}

func (e switchEvent) kind() string {
	if t := strings.TrimSpace(e.Type); t != "" {
		return t
	}
	return strings.TrimSpace(e.Event)
}

func (e switchEvent) doneValue() uint64 {
	if e.DoneBytes != nil {
		return bytesValue(*e.DoneBytes)
	}
	if e.Done != nil {
		return bytesValue(*e.Done)
	}
	return 0
}

func (e switchEvent) totalValue() uint64 {
	if e.TotalBytes != nil {
		return bytesValue(*e.TotalBytes)
	}
	if e.Total != nil {
		return bytesValue(*e.Total)
	}
	return 0
}

func (e switchEvent) speedValue() *uint64 {
	if e.BytesPerSec != nil {
		v := bytesValue(*e.BytesPerSec)
		return &v
	}
	if e.BytesPerSecond != nil {
		v := bytesValue(*e.BytesPerSecond)
		return &v
	}
	return nil
}

func (e switchEvent) effectiveCode() string {
	if c := strings.TrimSpace(e.Code); c != "" {
		return c
	}
	return strings.TrimSpace(e.ErrorCode)
}

func (e switchEvent) effectiveMessage() string {
	if m := strings.TrimSpace(e.Message); m != "" {
		return clip(m, 4000)
	}
	return clip(strings.TrimSpace(e.Detail), 4000)
}

func (e switchEvent) refusal() *wire.LocalModelActionRefusal {
	code := e.effectiveCode()
	switch code {
	case "BUSY", CodeModelBusy:
		code = CodeModelBusy
	case CodeVariantUpgradeUnsupported:
	default:
		if !slices.Contains(errorCodes, code) {
			code = "UNKNOWN_ERROR"
		}
	}
	refusal := &wire.LocalModelActionRefusal{
		Code:                code,
		Detail:              e.effectiveMessage(),
		NeedBytes:           counter(e.NeedBytes),
		FreeBytes:           counter(e.FreeBytes),
		SpaceSaverNeedBytes: counter(e.SpaceSaverNeedBytes),
		ReclaimableOldBytes: counter(e.ReclaimableOldBytes),
	}
	if refusal.FreeBytes == nil {
		refusal.FreeBytes = counter(e.HaveBytes)
	}
	if e.SpaceSaverPossible != nil {
		v := *e.SpaceSaverPossible
		refusal.SpaceSaverPossible = &v
	}
	return refusal
}
