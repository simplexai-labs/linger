package localtools

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

const (
	// HandoffPacketSchemaVersion is the current schema version for compact
	// cross-engine handoff packets exchanged between Skydive and Linger CUA.
	HandoffPacketSchemaVersion = 1
	// MaxHandoffPacketBytes caps serialized HandoffPacketV1 payloads (~200-300
	// tokens) so neither Skydive LiveLedger nor Pi KV cache is polluted.
	MaxHandoffPacketBytes = 2048
	// MaxHandoffCompletedSteps caps the number of completed step summaries.
	MaxHandoffCompletedSteps = 5
	// MaxHandoffSummaryLines caps the visual anchor summary line count.
	MaxHandoffSummaryLines = 3
)

// HandoffTarget identifies the target application, window, or page of a
// cross-engine handoff without supplying local executable paths or credentials.
type HandoffTarget struct {
	BundleID  string `json:"bundle_id,omitempty"`
	PID       int    `json:"pid,omitempty"`
	WindowID  int64  `json:"window_id,omitempty"`
	URL       string `json:"url,omitempty"`
	DisplayID int    `json:"display_id,omitempty"`
}

// HandoffVisualAnchor carries at most a 3-line summary and an optional opaque
// frame reference ID.
type HandoffVisualAnchor struct {
	Summary  string `json:"summary,omitempty"`
	FrameRef string `json:"frame_ref,omitempty"`
}

// HandoffPacketV1 is the canonical compact structured handoff packet between
// foreground Skydive and background Linger CUA / Browser-Use.
type HandoffPacketV1 struct {
	SchemaVersion         int                  `json:"schema_version"`
	HandoffID             string               `json:"handoff_id"`
	Direction             string               `json:"direction"`
	Surface               string               `json:"surface"`
	ReasonCode            string               `json:"reason_code"`
	Goal                  string               `json:"goal"`
	CompletedSteps        []string             `json:"completed_steps,omitempty"`
	Target                *HandoffTarget       `json:"target,omitempty"`
	VisualAnchor          *HandoffVisualAnchor `json:"visual_anchor,omitempty"`
	Priority              string               `json:"priority"`
	RequiresPhysicalLease bool                 `json:"requires_physical_lease"`
}

// UIEscalationHint is the structured escalation metadata attached to ui_exec
// error payloads so callers can back off cleanly or hand off to foreground
// visual control without matching human-readable error prose.
type UIEscalationHint struct {
	ReasonCode      string `json:"reason_code"`
	RetryAfterMS    int64  `json:"retry_after_ms,omitempty"`
	HolderOwnerKind string `json:"holder_owner_kind,omitempty"`
	BundleID        string `json:"bundle_id,omitempty"`
	PID             int    `json:"pid,omitempty"`
	WindowID        int64  `json:"window_id,omitempty"`
}

var (
	validHandoffDirections = map[string]bool{
		"skydive_to_cua": true,
		"cua_to_skydive": true,
	}
	validHandoffSurfaces = map[string]bool{
		"web":       true,
		"desktop":   true,
		"apps":      true,
		"workspace": true,
	}
	validHandoffReasons = map[string]bool{
		"background_requested":  true,
		"structured_batch":      true,
		"ax_ineligible":         true,
		"tree_truncated":        true,
		"canvas_visual_needed":  true,
		"foreground_lease_held": true,
		"user_interrupt":        true,
	}
	validHandoffPriorities = map[string]bool{
		"foreground": true,
		"background": true,
	}
	handoffFrameRefPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

func hasControlChar(s string) bool {
	for i := range len(s) {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

// ValidateHandoffPacket enforces schema, allowlist, and size limits on a
// HandoffPacketV1 payload.
func ValidateHandoffPacket(packet HandoffPacketV1) error {
	if packet.SchemaVersion != HandoffPacketSchemaVersion {
		return fmt.Errorf("unsupported handoff packet schema_version %d", packet.SchemaVersion)
	}
	if len(packet.HandoffID) > 128 || strings.TrimSpace(packet.HandoffID) == "" || hasControlChar(packet.HandoffID) {
		return errors.New("handoff_id must be 1..128 printable characters")
	}
	if !validHandoffDirections[packet.Direction] {
		return fmt.Errorf("invalid handoff direction %q", packet.Direction)
	}
	if !validHandoffSurfaces[packet.Surface] {
		return fmt.Errorf("invalid handoff surface %q", packet.Surface)
	}
	if !validHandoffReasons[packet.ReasonCode] {
		return fmt.Errorf("invalid handoff reason_code %q", packet.ReasonCode)
	}
	if len(packet.Goal) > 600 || strings.TrimSpace(packet.Goal) == "" {
		return errors.New("goal must be 1..600 bytes")
	}
	if !validHandoffPriorities[packet.Priority] {
		return fmt.Errorf("invalid handoff priority %q", packet.Priority)
	}
	if len(packet.CompletedSteps) > MaxHandoffCompletedSteps {
		return fmt.Errorf("completed_steps exceeds maximum of %d", MaxHandoffCompletedSteps)
	}
	for _, step := range packet.CompletedSteps {
		if len(step) > 200 {
			return errors.New("completed_steps entry exceeds 200 bytes")
		}
	}
	if packet.Target != nil {
		if len(packet.Target.BundleID) > 128 || strings.ContainsAny(packet.Target.BundleID, `/\`) || hasControlChar(packet.Target.BundleID) {
			return errors.New("target.bundle_id must be at most 128 printable characters without path separators")
		}
		if packet.Target.PID < 0 || packet.Target.WindowID < 0 || packet.Target.DisplayID < 0 {
			return errors.New("target numeric identifiers must be non-negative")
		}
		if packet.Target.URL != "" {
			if len(packet.Target.URL) > 512 {
				return errors.New("target.url exceeds 512 bytes")
			}
			parsed, err := url.Parse(packet.Target.URL)
			if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil {
				return errors.New("target.url must be an http or https URL without credentials")
			}
		}
	}
	if packet.VisualAnchor != nil {
		if ref := packet.VisualAnchor.FrameRef; ref != "" {
			if !handoffFrameRefPattern.MatchString(ref) || strings.Contains(ref, "..") {
				return errors.New("visual_anchor.frame_ref must be an opaque identifier")
			}
		}
		if summary := strings.TrimSpace(packet.VisualAnchor.Summary); summary != "" {
			if len(strings.Split(summary, "\n")) > MaxHandoffSummaryLines {
				return fmt.Errorf("visual_anchor.summary exceeds %d lines", MaxHandoffSummaryLines)
			}
		}
	}
	encoded, err := json.Marshal(packet)
	if err != nil {
		return err
	}
	if len(encoded) > MaxHandoffPacketBytes {
		return fmt.Errorf("handoff packet exceeds %d-byte limit (%d bytes)", MaxHandoffPacketBytes, len(encoded))
	}
	return nil
}
