package transport

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"slices"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

// The Gateway limits the whole frame, including the runtime catalogs. Each
// container contributes at most one first child and one more per comma.
// Punctuation inside strings can only overestimate the number of nodes.
func fitsDiagnosticsFrame(raw []byte) bool {
	const maxNodes = 65_536 // contracts/runner-gateway/asyncapi.yaml
	if len(raw) > MaxFrameBytes {
		return false
	}
	containers := bytes.Count(raw, []byte("[")) + bytes.Count(raw, []byte("{"))
	if 1+containers+bytes.Count(raw, []byte(",")) <= maxNodes {
		return true
	}
	// Only decode borderline frames. A long SVG or message can contain
	// thousands of delimiters that are not nodes in the Gateway validator.
	var root any
	return json.Unmarshal(raw, &root) == nil && diagnosticNodes(root) <= maxNodes
}

func diagnosticNodes(value any) int {
	n := 1
	switch v := value.(type) {
	case []any:
		for _, child := range v {
			n += diagnosticNodes(child)
		}
	case map[string]any:
		for _, child := range v {
			n += diagnosticNodes(child)
		}
	}
	return n
}

func marshalGatewayEvent(value any) ([]byte, error) {
	raw, err := json.Marshal(value)
	frame, ok := value.(wire.RunnerRuntimeDiagnostics)
	if err != nil || !ok || frame.PluginInventory == nil || fitsDiagnosticsFrame(raw) {
		return raw, err
	}

	// Only compact the wire projection. Agent bindings use the full tool set.
	inventory := *frame.PluginInventory
	inventory.Plugins = slices.Clone(inventory.Plugins)
	frame.PluginInventory = &inventory
	for i := range inventory.Plugins {
		p := &inventory.Plugins[i]
		p.Connectors = slices.Clone(p.Connectors)
		for j := range p.Connectors {
			c := &p.Connectors[j]
			c.ToolNames = c.ToolNames[:min(1, len(c.ToolNames))]
		}
	}
	raw, err = json.Marshal(frame)
	if err != nil || fitsDiagnosticsFrame(raw) {
		return raw, err
	}

	// Large packages can also repeat model catalogs and rich descriptions.
	// Retain identities, settings, authorization, and readiness for every plugin.
	for i := range inventory.Plugins {
		p := &inventory.Plugins[i]
		p.IconSvg, p.Description, p.InstallHint = "", "", ""
		p.Models = []wire.RuntimeModel{}
		p.Skills = slices.Clone(p.Skills)
		for j := range p.Skills {
			p.Skills[j].Description = p.Skills[j].Name
		}
		for j := range p.Connectors {
			p.Connectors[j].Description, p.Connectors[j].Message = "", ""
		}
	}
	raw, err = json.Marshal(frame)
	if err != nil || fitsDiagnosticsFrame(raw) {
		return raw, err
	}
	// Do not disconnect a Computer or report an empty list when even the
	// mandatory metadata cannot fit alongside the runtime diagnostics.
	slog.Warn("local_plugin.inventory_omitted", "plugin_count", len(inventory.Plugins), "frame_bytes", len(raw))
	frame.PluginInventory = nil
	return json.Marshal(frame)
}
