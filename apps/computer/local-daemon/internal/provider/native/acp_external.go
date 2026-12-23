package native

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

const externalDefaultModel = "acp-default"

// One resident per Context. The launch shape distinguishes plugins even when they share a binary.
var acpExternalResidents = newResidentTable[*acpProcess]("acp")

func acpExternalResidentStore() residentStore { return acpExternalResidents }

// StopParkedExternalACPResidents stops any parked external ACP resident
// processes matching pluginID (or all external ACP residents when pluginID is
// empty) for reason.
func StopParkedExternalACPResidents(pluginID, reason string) error {
	id := strings.TrimSpace(pluginID)
	if id == "" {
		_, err := acpExternalResidents.invalidateAll(reason, slog.Default())
		return err
	}
	_, err := acpExternalResidents.stopWhere(reason, func(p *acpProcess) bool {
		return p.shape != nil && p.shape.pluginID == id
	}, slog.Default())
	return err
}

func newExternalACPRuntime(profile Profile) Runtime {
	displayName := strings.TrimSpace(profile.PluginName)
	if displayName == "" {
		displayName = "ACP"
	}
	launchArgs := slices.Clone(profile.PluginArgs)
	dialect := &acpDialect{
		ID:           "acp",
		DisplayName:  displayName,
		DefaultModel: externalDefaultModel,
		TurnIDPrefix: "acp-turn-",
		TextIDPrefix: "acp-text-",
		CallIDPrefix: "acp-call-",
		Residents:    acpExternalResidents,
		FormatPrompt: func(prompt string, spec RunSpec, resumed bool) string {
			if !resumed {
				return acpBuildSystemInstructionsPrompt(prompt, spec, false)
			}
			// A resumed session can remember revoked Skills and stale tool failures.
			// Include only current names, never server URLs, commands or credentials.
			index := profile.PluginSkillPrompt
			if index == "" {
				index = "<plugin_skills>No local plugin Skills are active.</plugin_skills>"
			}
			_, servers, _ := decodeMCPDocument(mcpNamespace(spec.MCPServers))
			names, _ := json.Marshal(acpServerNames(servers))
			index += "\nConfigured MCP servers for this turn: " + string(names) + ". Check the current tools before relying on earlier availability or failures."
			return acpBuildSystemInstructionsPrompt(prompt, RunSpec{SystemPrompt: index}, false)
		},
		ResolveProgram: func(p Profile) (string, error) {
			prog := strings.TrimSpace(p.Program)
			if prog == "" {
				return "", errors.New(displayName + " executable path is required")
			}
			if filepath.IsAbs(prog) {
				return prog, nil
			}
			return exec.LookPath(prog)
		},
		PrepareLaunch: func(_ RunSpec, _ Profile) ([]string, acpHooks, string, string, string, error) {
			return slices.Clone(launchArgs), nil, "", "", "", nil
		},
	}
	return newACPRuntime(profile, dialect)
}
