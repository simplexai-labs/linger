package runtimesetup

import (
	"context"
	"os/exec"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

func (m *Manager) logout(ctx context.Context, req ActRequest) (wire.RuntimeSetupStatus, error) {
	kind := req.Runtime
	if (kind != "claude" && kind != "antigravity") || req.Method != "" || req.Code != "" {
		return wire.RuntimeSetupStatus{}, &SetupError{Code: "RUNTIME_SETUP_INVALID", Message: "Invalid runtime sign-out request"}
	}
	busy := &SetupError{Code: "RUNTIME_SETUP_BUSY", Message: "Wait for runtime setup to finish before signing out", Retryable: true}
	if !m.setupGate.TryLock() {
		return wire.RuntimeSetupStatus{}, busy
	}
	defer m.setupGate.Unlock()
	m.mu.Lock()
	job := m.jobs[kind]
	if job != nil && (job.startingLogin || job.status.Phase == "installing" || job.status.Phase == "awaiting_oauth" || job.status.Phase == "completing") {
		m.mu.Unlock()
		return wire.RuntimeSetupStatus{}, busy
	}
	delete(m.jobs, kind)
	m.mu.Unlock()

	failure := &SetupError{Code: "RUNTIME_SETUP_FAILED", Message: "Could not verify runtime sign-out", Retryable: true}
	if m.opts.RefreshDiagnostics == nil || m.opts.CurrentStatus == nil {
		return wire.RuntimeSetupStatus{}, failure
	}
	env := m.environment()
	executable, err := m.resolveExecutable(kind, env)
	if err != nil {
		return wire.RuntimeSetupStatus{}, &SetupError{Code: "RUNTIME_NOT_INSTALLED", Message: "Runtime not installed"}
	}
	args := []string{"logout"}
	if kind == "claude" {
		args = []string{"auth", "logout"}
	}
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Env = envList(env)
	cmd.Dir = resolveHomeDir(env)
	// The provider may print the account identity. Never forward CLI output.
	err = cmd.Run()
	m.opts.RefreshDiagnostics(ctx)
	if err != nil || ctx.Err() != nil {
		return wire.RuntimeSetupStatus{}, failure
	}
	switch m.currentDiscoveredStatus(kind) {
	case "authentication_required":
		return wire.RuntimeSetupStatus{Runtime: kind, Phase: "installed"}, nil
	case "ready":
		// Environment credentials may still authenticate a signed-out CLI.
		return wire.RuntimeSetupStatus{Runtime: kind, Phase: "ready"}, nil
	default:
		return wire.RuntimeSetupStatus{}, failure
	}
}
