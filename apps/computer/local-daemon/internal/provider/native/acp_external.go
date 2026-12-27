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

// Resolve the stable instructions before adding the per-turn capability index.
func acpSystemInstructions(spec RunSpec) string {
	if instructions := strings.TrimSpace(spec.SystemPrompt); instructions != "" {
		return instructions
	}
	var parts []string
	for _, text := range []*string{spec.BaseInstructions, spec.DeveloperInstructions} {
		if text != nil && strings.TrimSpace(*text) != "" {
			parts = append(parts, strings.TrimSpace(*text))
		}
	}
	return strings.Join(parts, "\n\n")
}

// Standard ACP carries instructions in the prompt. A resumed session can
// remember revoked Skills or stale tools, even when the instructions match.
func acpExternalPrompt(prompt string, spec RunSpec, skills string) string {
	if spec.ResumeID != "" {
		if skills == "" {
			skills = "<plugin_skills>No local plugin Skills are active.</plugin_skills>"
		}
		// Only names belong in the prompt, never URLs, commands or credentials.
		_, servers, _ := decodeMCPDocument(mcpNamespace(spec.MCPServers))
		names, _ := json.Marshal(acpServerNames(servers))
		skills += "\nConfigured MCP servers for this turn: " + string(names) + ". Check the current tools before relying on earlier availability or failures."
	}
	instructions := withPluginSkills(spec.SystemPrompt, skills)
	if instructions == "" {
		return prompt
	}
	return "<system_instructions>\n" + instructions + "\n</system_instructions>\n\n<user_message>\n" + prompt + "\n</user_message>"
}
