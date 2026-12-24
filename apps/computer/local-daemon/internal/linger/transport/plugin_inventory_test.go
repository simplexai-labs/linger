package transport

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

func TestRuntimeFrameBoundsAggregatePluginInventory(t *testing.T) {
	for _, tc := range []struct {
		name           string
		plugins, width int
		compact        bool
	}{
		{"ordinary", 1, 8, false},
		{"bytes", 16, 128, true},
		{"nodes", 32, 8, true},
		{"punctuation", 8, 8, false},
		{"rich", 32, 8, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			names := make([]string, 128)
			for i := range names {
				names[i] = fmt.Sprintf("t%0*d", tc.width-1, i)
			}
			inventory := &wire.PluginInventory{AllowUnverified: true}
			for i := 0; i < tc.plugins; i++ {
				p := wire.PluginDiagnostic{
					ID: fmt.Sprintf("plugin%d", i), Name: "Test", Source: "local",
					Enabled: true, Installed: true, Status: "ready", Fingerprint: strings.Repeat("a", 64),
					AllowedEnv: []wire.PluginEnvKeySpec{}, ConfiguredEnvKeys: []string{},
					Models: []wire.RuntimeModel{}, Capabilities: []string{"connector"},
				}
				for j := range 16 {
					p.Connectors = append(p.Connectors, wire.PluginConnector{
						ID: fmt.Sprintf("server%d", j), Name: "Server",
						Transport: "stdio", Status: "ready", ToolNames: names,
					})
				}
				if tc.name == "punctuation" {
					for j := range p.Connectors {
						p.Connectors[j].Message = strings.Repeat(",", 512)
					}
				}
				if tc.name == "rich" {
					p.Capabilities = append(p.Capabilities, "skill")
					for j := range 32 {
						p.Skills = append(p.Skills, wire.PluginSkill{
							Name: fmt.Sprintf("skill%d", j), Description: strings.Repeat("&", 1024),
						})
					}
				}
				inventory.Plugins = append(inventory.Plugins, p)
			}
			stamp := time.Now().UTC().Format(time.RFC3339Nano)
			frame := wire.RunnerRuntimeDiagnostics{
				Type: wire.TypeRunnerRuntimeDiagnostics, ProtocolVersion: "2",
				RunnerID: "computer-test", SentAt: stamp, Revision: 1, PluginInventory: inventory,
				RuntimeDiagnostics: []wire.RuntimeDiagnostic{{
					Type: "codex", Protocol: "app-server", Status: "ready",
					CheckedAt: stamp, Models: []wire.RuntimeModel{},
				}},
			}
			raw, err := marshalGatewayEvent(frame)
			if err != nil || len(raw) > MaxFrameBytes {
				t.Fatalf("diagnostics frame size=%d, err=%v", len(raw), err)
			}
			var got wire.RunnerRuntimeDiagnostics
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if got.PluginInventory == nil || len(got.PluginInventory.Plugins) != tc.plugins {
				t.Fatal("missing inventory")
			}
			for i, p := range got.PluginInventory.Plugins {
				original := inventory.Plugins[i]
				if p.ID != original.ID || p.Fingerprint != original.Fingerprint || !p.Enabled || len(p.Connectors) != 16 {
					t.Fatal("lost plugin identity or grant")
				}
				if tc.name == "rich" && (len(p.Skills) != 32 || p.Skills[0].Description != "skill0" || len(original.Skills[0].Description) != 1024) {
					t.Fatal("lost Skill or modified its source description")
				}
				for j, c := range p.Connectors {
					if c.Status != "ready" || len(c.ToolNames) == 0 || (len(c.ToolNames) < len(names)) != tc.compact || len(original.Connectors[j].ToolNames) != len(names) {
						t.Fatal("incorrect connector projection or mutated inventory")
					}
				}
			}
		})
	}
}

func TestRuntimeFrameReportsOmittedInventoryWithoutPluginData(t *testing.T) {
	var logs strings.Builder
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(previous)

	frame := wire.RunnerRuntimeDiagnostics{
		RunnerID: "computer-test",
		PluginInventory: &wire.PluginInventory{Plugins: []wire.PluginDiagnostic{{
			ID: "private-plugin", Name: strings.Repeat("x", MaxFrameBytes),
		}}},
	}
	raw, err := marshalGatewayEvent(frame)
	if err != nil || !fitsDiagnosticsFrame(raw) {
		t.Fatalf("diagnostics frame size=%d, err=%v", len(raw), err)
	}
	var got wire.RunnerRuntimeDiagnostics
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.PluginInventory != nil || got.RunnerID != frame.RunnerID || len(frame.PluginInventory.Plugins) != 1 {
		t.Fatal("expected only the wire inventory to be omitted")
	}
	log := logs.String()
	if !strings.Contains(log, "local_plugin.inventory_omitted") || !strings.Contains(log, "plugin_count=1") ||
		!strings.Contains(log, "frame_bytes=") || strings.Contains(log, "private-plugin") || strings.Contains(log, "xxxxxxxx") {
		t.Fatal("expected a size warning without plugin metadata")
	}
}
