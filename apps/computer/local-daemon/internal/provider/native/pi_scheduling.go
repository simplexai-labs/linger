package native

import (
	"context"
	_ "embed"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
)

const (
	piSchedulingFileName = "linger-scheduling.json"
	piSchedulingExtName  = "pi_scheduling.mjs"
)

//go:embed pi_scheduling.mjs
var piSchedulingExtensionSource []byte

// SchedulingMetadata carries optional WS3 host-wide local model queue
// scheduling hints forwarded strictly to the managed on-device ModelServer.
// Remote Kits, BYOK, self-hosted, and hosted providers MUST NEVER receive
// these headers.
type SchedulingMetadata struct {
	Tier                 string `json:"tier,omitempty"`
	Priority             *int   `json:"priority,omitempty"`
	BlockingParentCallID string `json:"blocking_parent_call_id,omitempty"`
	RoomID               string `json:"room_id,omitempty"`
	RunKind              string `json:"run_kind,omitempty"`
	SessionKey           string `json:"session_key,omitempty"`
	RequestID            string `json:"request_id,omitempty"`
}

// Clone returns a deep copy of m, or nil when m is nil.
func (m *SchedulingMetadata) Clone() *SchedulingMetadata {
	if m == nil {
		return nil
	}
	copied := *m
	if m.Priority != nil {
		p := *m.Priority
		copied.Priority = &p
	}
	return &copied
}

// Headers returns the validated, allowlisted X-Linger-* scheduling HTTP headers
// for ModelServer /v1/chat/completions, or nil when no valid headers are set.
func (m *SchedulingMetadata) Headers() map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, 7)
	switch strings.TrimSpace(m.Tier) {
	case "interactive", "background", "system":
		out["X-Linger-Tier"] = strings.TrimSpace(m.Tier)
	}
	if m.Priority != nil && *m.Priority >= 0 && *m.Priority <= 100 {
		out["X-Linger-Priority"] = strconv.Itoa(*m.Priority)
	}
	if v := sanitizeSchedulingQueueID(m.BlockingParentCallID); v != "" {
		out["X-Linger-Blocking-Parent"] = v
	}
	if v := sanitizeSchedulingHeaderValue(m.SessionKey, 200); v != "" && !strings.HasPrefix(v, "__") {
		out["X-Linger-Session-Key"] = v
	}
	if v := sanitizeSchedulingQueueID(m.RequestID); v != "" {
		out["X-Linger-Request-Id"] = v
	}
	if v := sanitizeSchedulingHeaderValue(m.RoomID, 128); v != "" {
		out["X-Linger-Room-Id"] = v
	}
	switch strings.TrimSpace(m.RunKind) {
	case "chat", "routine", "follow_up", "task", "compact", "warmup":
		out["X-Linger-Run-Kind"] = strings.TrimSpace(m.RunKind)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeSchedulingQueueID(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 128 {
		return ""
	}
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		isAlphaNum := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '.' && c != '_' && c != ':' && c != '/' && c != '-' {
			return ""
		}
	}
	return trimmed
}

func sanitizeSchedulingHeaderValue(raw string, maxLen int) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxLen {
		return ""
	}
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if c < 0x20 || c > 0x7e {
			return ""
		}
	}
	return trimmed
}

type schedulingContextKey struct{}

// WithSchedulingMetadata attaches optional WS3 scheduling metadata to ctx for
// downstream Pi compaction or prefix warm-up execution.
func WithSchedulingMetadata(ctx context.Context, meta *SchedulingMetadata) context.Context {
	if meta == nil {
		return ctx
	}
	return context.WithValue(ctx, schedulingContextKey{}, meta.Clone())
}

// SchedulingMetadataFromContext retrieves optional WS3 scheduling metadata from ctx.
func SchedulingMetadataFromContext(ctx context.Context) *SchedulingMetadata {
	if ctx == nil {
		return nil
	}
	meta, _ := ctx.Value(schedulingContextKey{}).(*SchedulingMetadata)
	return meta.Clone()
}

// WritePiSchedulingFile atomically writes (or removes when empty) the private
// per-turn scheduling header sidecar inside dir so a live Pi extension injects
// fresh X-Linger-* headers on on-device ModelServer requests without restarting
// resident processes.
func WritePiSchedulingFile(dir string, meta *SchedulingMetadata) (string, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return "", nil
	}
	target := filepath.Join(dir, piSchedulingFileName)
	headers := meta.Headers()
	if len(headers) == 0 {
		_ = os.Remove(target)
		return target, nil
	}
	if err := privatefs.EnsureDir(dir); err != nil {
		return "", err
	}
	payload, err := json.Marshal(struct {
		Headers map[string]string `json:"headers"`
	}{Headers: headers})
	if err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".linger-scheduling-*.tmp")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	return target, nil
}

// ClearPiSchedulingFile removes any per-turn scheduling header sidecar from dir.
func ClearPiSchedulingFile(dir string) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return
	}
	_ = os.Remove(filepath.Join(dir, piSchedulingFileName))
}

// WritePiSchedulingExtension writes the embedded minimal before_provider_headers
// extension into dir and returns its path for `pi --extension`.
func WritePiSchedulingExtension(dir string) (string, error) {
	if err := privatefs.EnsureDir(dir); err != nil {
		return "", err
	}
	extPath := filepath.Join(dir, piSchedulingExtName)
	if err := privatefs.WriteFile(extPath, piSchedulingExtensionSource, true); err != nil {
		return "", err
	}
	return extPath, nil
}
