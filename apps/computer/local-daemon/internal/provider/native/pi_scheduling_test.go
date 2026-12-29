package native

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSchedulingMetadataHeadersAllowlistAndSanitization(t *testing.T) {
	p := 42
	meta := &SchedulingMetadata{
		Tier:                 "interactive",
		Priority:             &p,
		BlockingParentCallID: "op-parent-1",
		SessionKey:           "room:main",
		RequestID:            "req-123",
		RoomID:               "room-456",
		RunKind:              "chat",
	}
	headers := meta.Headers()
	want := map[string]string{
		"X-Linger-Tier":            "interactive",
		"X-Linger-Priority":        "42",
		"X-Linger-Blocking-Parent": "op-parent-1",
		"X-Linger-Session-Key":     "room:main",
		"X-Linger-Request-Id":      "req-123",
		"X-Linger-Room-Id":         "room-456",
		"X-Linger-Run-Kind":        "chat",
	}
	if len(headers) != len(want) {
		t.Fatalf("headers = %v, want %v", headers, want)
	}
	for k, v := range want {
		if headers[k] != v {
			t.Fatalf("header %s = %q, want %q", k, headers[k], v)
		}
	}

	// Hostile / invalid values must be dropped silently rather than emitted.
	oob := 101
	bad := &SchedulingMetadata{
		Tier:                 "superadmin",
		Priority:             &oob,
		BlockingParentCallID: "bad\r\nX-Injected: 1",
		SessionKey:           "__internal_reserved",
		RequestID:            strings.Repeat("x", 129),
		RoomID:               "room\x00null",
		RunKind:              "unknown_kind",
	}
	if got := bad.Headers(); got != nil {
		t.Fatalf("invalid metadata emitted headers: %v", got)
	}
}

func TestWriteAndClearPiSchedulingFileAndExtension(t *testing.T) {
	dir := t.TempDir()
	extPath, err := WritePiSchedulingExtension(dir)
	if err != nil {
		t.Fatalf("WritePiSchedulingExtension: %v", err)
	}
	if filepath.Base(extPath) != piSchedulingExtName {
		t.Fatalf("extPath = %q", extPath)
	}
	data, err := os.ReadFile(extPath)
	if err != nil || !strings.Contains(string(data), "isOnDeviceLocalKitModel") {
		t.Fatalf("extension source invalid: err=%v len=%d", err, len(data))
	}

	p := 10
	filePath, err := WritePiSchedulingFile(dir, &SchedulingMetadata{
		Tier:       "interactive",
		Priority:   &p,
		RunKind:    "chat",
		SessionKey: "ctx-1",
		RequestID:  "op-1",
	})
	if err != nil {
		t.Fatalf("WritePiSchedulingFile: %v", err)
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Headers map[string]string `json:"headers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Headers["X-Linger-Tier"] != "interactive" || doc.Headers["X-Linger-Priority"] != "10" || doc.Headers["X-Linger-Request-Id"] != "op-1" {
		t.Fatalf("unexpected file headers: %v", doc.Headers)
	}

	// ClearPiSchedulingFile removes the sidecar cleanly.
	ClearPiSchedulingFile(dir)
	if _, err := os.Stat(filePath); !os.IsNotExist(err) {
		t.Fatalf("expected scheduling file removed, stat err = %v", err)
	}

	// Context propagation clones cleanly.
	ctx := WithSchedulingMetadata(context.Background(), &SchedulingMetadata{Tier: "background", RunKind: "compact"})
	got := SchedulingMetadataFromContext(ctx)
	if got == nil || got.Tier != "background" || got.RunKind != "compact" {
		t.Fatalf("context metadata = %+v", got)
	}
}

func TestPiModelSessionSignatureInvariantToSchedulingMetadata(t *testing.T) {
	rt := PiModelRuntime{
		Executable: "/usr/bin/pi",
		Version:    "1.0.0",
		Model:      "localmodels-lib-qwen4/qwen4-35b",
		Dir:        "/tmp/work",
	}
	baseCall := PiModelCall{
		Instructions: "You are helpful.",
		Effort:       "low",
	}
	p := 10
	schedCall := baseCall
	schedCall.Scheduling = &SchedulingMetadata{
		Tier:      "background",
		Priority:  &p,
		RunKind:   "warmup",
		RequestID: "warmup-1",
	}
	if sigA, sigB := piModelSessionSignature(rt, baseCall), piModelSessionSignature(rt, schedCall); sigA != sigB {
		t.Fatalf("resident Pi session signature drifted with scheduling metadata: %s vs %s", sigA, sigB)
	}
}
