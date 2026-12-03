package provider

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
)

func TestStepcodeProbeOutcome(t *testing.T) {
	models := native.ModelList{Models: []native.ModelOption{{ID: "provider/model", Label: "Model", Provider: "provider"}}}
	for _, tc := range []struct {
		name       string
		probe      native.StepcodeProbe
		skip       bool
		wantStatus string
		wantCode   string
	}{
		{name: "ready", probe: native.StepcodeProbe{Version: "1.2.3", Models: models}, wantStatus: "ready"},
		{name: "authentication", probe: native.StepcodeProbe{Version: "1.2.3", AuthenticationRequired: true}, wantStatus: "authentication_required", wantCode: "RUNTIME_AUTHENTICATION_REQUIRED"},
		{name: "empty catalog", probe: native.StepcodeProbe{Version: "1.2.3"}, wantStatus: "error", wantCode: "RUNTIME_DIAGNOSTIC_FAILED"},
		{name: "skip catalog", probe: native.StepcodeProbe{Version: "1.2.3"}, skip: true, wantStatus: "ready"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outcome := stepcodeProbeOutcome(tc.probe, tc.skip)
			if outcome.Status != tc.wantStatus || outcome.Code != tc.wantCode || !outcome.protocolVerified {
				t.Fatalf("outcome = %+v", outcome)
			}
		})
	}
}

func TestStepcodeProbeRequiresBundledSDK(t *testing.T) {
	root := t.TempDir()
	executable := filepath.Join(root, "StepCode.exe")
	if err := os.WriteFile(executable, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	outcome := probeStepcode(context.Background(), executable, map[string]string{}, 1, probeOptions{})
	if outcome.Status != "error" || outcome.Code != "RUNTIME_DIAGNOSTIC_FAILED" {
		t.Fatalf("outcome = %+v, want diagnostic failure", outcome)
	}
}
