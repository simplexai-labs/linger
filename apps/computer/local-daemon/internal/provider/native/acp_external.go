package native

import (
	"errors"
	"log/slog"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// acpExternalResidents keys each external ACP 1.0 CLI process by
// `<harnessID>\x00<contextKey>`.
var acpExternalResidents = newResidentTable[*acpProcess]("acp")

func acpExternalResidentStore() residentStore { return acpExternalResidents }

func acpExternalResidentKey(profile Profile) string {
	ctxKey := strings.TrimSpace(profile.ContextKey)
	if ctxKey == "" {
		return ""
	}
	harnessID := strings.TrimSpace(profile.HarnessID)
	if harnessID == "" {
		return ctxKey
	}
	return harnessID + "\x00" + ctxKey
}

// StopParkedExternalACPResidents stops any parked external ACP resident
// processes matching harnessID (or all external ACP residents when harnessID is
// empty) for reason.
func StopParkedExternalACPResidents(harnessID, reason string) error {
	id := strings.TrimSpace(harnessID)
	if id == "" {
		_, err := acpExternalResidents.invalidateAll(reason, slog.Default())
		return err
	}
	prefix := id + "\x00"
	_, err := acpExternalResidents.stopWhere(reason, func(p *acpProcess) bool {
		return p.res.key == id || strings.HasPrefix(p.res.key, prefix)
	}, slog.Default())
	return err
}

func newExternalACPRuntime(profile Profile) Runtime {
	displayName := strings.TrimSpace(profile.HarnessName)
	if displayName == "" {
		displayName = "ACP"
	}
	launchArgs := slices.Clone(profile.HarnessArgs)
	dialect := &acpDialect{
		ID:           "acp",
		DisplayName:  displayName,
		DefaultModel: "acp-default",
		TurnIDPrefix: "acp-turn-",
		TextIDPrefix: "acp-text-",
		CallIDPrefix: "acp-call-",
		Residents:    acpExternalResidents,
		ResidentKey:  acpExternalResidentKey,
		FormatPrompt: acpBuildSystemInstructionsPrompt,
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
		PrepareLaunch: func(_ RunSpec, _ Profile) ([]string, *AntigravityHookEndpoint, string, string, string, error) {
			return slices.Clone(launchArgs), nil, "", "", "", nil
		},
	}
	if strings.TrimSpace(profile.HarnessID) == workBuddyHarnessID {
		dialect.OpenCall = workBuddyOpenSession(false)
	}
	return newACPRuntime(profile, dialect)
}
