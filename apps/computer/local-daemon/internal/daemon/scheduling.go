package daemon

import (
	"strings"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

func schedulingIntPtr(v int) *int {
	return &v
}

// schedulingFromWire converts optional wire SchedulingMetadata into validated
// native.SchedulingMetadata with caller-supplied defaults when wire fields are
// omitted. Returns nil when no scheduling fields are populated.
func schedulingFromWire(
	wireMeta *wire.SchedulingMetadata,
	requestID string,
	fallbackSessionKey string,
	fallbackRoomID string,
	fallbackRunKind string,
	fallbackTier string,
	fallbackPriority *int,
) *native.SchedulingMetadata {
	meta := &native.SchedulingMetadata{
		RequestID: strings.TrimSpace(requestID),
	}
	if wireMeta != nil {
		meta.Tier = strings.TrimSpace(wireMeta.Tier)
		if wireMeta.Priority != nil && *wireMeta.Priority <= 100 {
			p := int(*wireMeta.Priority)
			meta.Priority = &p
		}
		meta.BlockingParentCallID = strings.TrimSpace(wireMeta.BlockingParentCallID)
		meta.RoomID = strings.TrimSpace(wireMeta.RoomID)
		meta.RunKind = strings.TrimSpace(wireMeta.RunKind)
		meta.SessionKey = strings.TrimSpace(wireMeta.SessionKey)
	}
	if meta.Tier == "" {
		meta.Tier = strings.TrimSpace(fallbackTier)
	}
	if meta.Priority == nil && fallbackPriority != nil && *fallbackPriority >= 0 && *fallbackPriority <= 100 {
		p := *fallbackPriority
		meta.Priority = &p
	}
	if meta.RunKind == "" {
		meta.RunKind = strings.TrimSpace(fallbackRunKind)
	}
	if meta.RoomID == "" {
		meta.RoomID = strings.TrimSpace(fallbackRoomID)
	}
	if meta.SessionKey == "" {
		candidate := strings.TrimSpace(fallbackSessionKey)
		if candidate != "" && !strings.HasPrefix(candidate, "__") {
			meta.SessionKey = candidate
		}
	}
	if len(meta.Headers()) == 0 {
		return nil
	}
	return meta
}
