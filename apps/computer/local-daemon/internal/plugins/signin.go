package plugins

import (
	"context"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/process"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/redact"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

const signInTimeout = 5 * time.Minute

// signInState is empty for a plugin without its own browser sign-in.
func (m *Manager) signInState(p resolvedPlugin) string {
	job := m.authorizations[connectorKey{plugin: p.spec.ID}]
	switch {
	case len(p.spec.LoginArgs) == 0 || m.disableACP:
		return ""
	case job != nil && !job.failed:
		return "pending"
	case job != nil:
		return "failed"
	// The CLI can lose an account it had before.
	case p.signedIn && p.diagnostic.Status != "authentication_required":
		return "signed_in"
	}
	return "available"
}

// signIn starts the CLI's own browser sign-in for a reviewed package. The
// caller holds writeMu. A CLI can need a while to open its page, so a repeated
// request must not start it over.
func (m *Manager) signIn(spec Spec, entry storedPluginEntry, input ConfigureInput, allow bool) (wire.PluginDiagnostic, error) {
	refuse := func(message string) (wire.PluginDiagnostic, error) {
		return wire.PluginDiagnostic{}, &PluginError{Code: CodeInvalidConfig, Message: message}
	}
	p, present := m.active[spec.ID]
	if !present || p.spec.fingerprint != spec.fingerprint {
		return refuse(changedPackageMessage)
	}
	if len(spec.LoginArgs) == 0 {
		return refuse(spec.Name + " does not support browser sign-in.")
	}
	if !spec.mayRunLocally(allow) || m.disableACP {
		return refuse(localExecutionDisabled)
	}
	if !specHasConfiguredCredential(spec, entry.Env, true) {
		return refuse("Complete the other required settings before signing in.")
	}
	env := m.runtimeEnvironment(m.baseEnvironment())
	maps.Copy(env, entry.Env)
	_, executable, _ := spec.findCommandExecutable(spec.Command, env)
	if executable == "" {
		return refuse(spec.Name + " is not installed on this Computer.")
	}
	key := connectorKey{plugin: spec.ID}
	if job := m.authorizations[key]; job != nil && !job.failed {
		return m.ownerDiagnostic(p), nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	job := &browserAuthorization{grant: p.grant, cancel: cancel}
	m.authorizations[key] = job
	m.mutationSeq++
	input.SignIn = nil
	input.signedIn = true
	go m.runSignIn(ctx, key, job, spec, executable, env, input)
	m.publishAttempt(spec.ID)
	return m.ownerDiagnostic(m.active[spec.ID]), nil
}

func (m *Manager) cancelSignIn(id string) {
	key := connectorKey{plugin: id}
	if job := m.authorizations[key]; job != nil {
		job.cancel()
		delete(m.authorizations, key)
	}
}

func (m *Manager) runSignIn(ctx context.Context, key connectorKey, job *browserAuthorization, spec Spec, executable string, env map[string]string, input ConfigureInput) {
	defer job.cancel()
	ok := spec.matchesFingerprint() && spec.runLogin(ctx, executable, env)
	m.writeMu.Lock()
	// A cancelled or superseded sign-in must not enable the plugin.
	if m.authorizations[key] != job {
		m.writeMu.Unlock()
		return
	}
	if ok {
		_, err := m.configureLocked(ctx, input, true)
		if ok = err == nil; ok {
			// Idle processes still hold the previous account.
			_ = native.StopParkedExternalACPResidents(spec.ID, "plugin_signed_in")
		} else {
			slog.Warn("local_plugin.sign_in_rejected", "plugin_id", spec.ID, "error", redact.Text(err.Error()))
		}
	}
	if m.authorizations[key] == job {
		if job.failed = !ok; ok {
			delete(m.authorizations, key)
		}
	}
	m.publishAttempt(spec.ID)
	m.writeMu.Unlock()
	if m.onChanged != nil {
		m.onChanged(context.Background())
	}
}

// runLogin reports whether the owner completed the sign-in. Its output can
// hold one-time links and codes, so it is discarded and never logged.
func (spec Spec) runLogin(ctx context.Context, executable string, env map[string]string) bool {
	ctx, cancel := context.WithTimeout(ctx, signInTimeout)
	defer cancel()
	home := env["HOME"]
	if home == "" {
		home = env["USERPROFILE"]
	}
	before := spec.loginFile(home)
	inv := native.NewInvocation(executable, nil).WithEnvironment(env)
	cmd := exec.Command(inv.Program, inv.Args(spec.LoginArgs...)...)
	cmd.Env, cmd.Dir = inv.Env, home
	// The CLI may have started the owner's browser, which must stay open.
	if err := process.StartDirectChild(cmd); err != nil {
		slog.Warn("local_plugin.sign_in_failed", "plugin_id", spec.ID, "error", redact.Text(err.Error()))
		return false
	}
	defer process.Release(cmd)
	finished := make(chan error, 1)
	go func() { finished <- cmd.Wait() }()
	select {
	case err := <-finished:
		if err != nil {
			slog.Warn("local_plugin.sign_in_failed", "plugin_id", spec.ID, "error", redact.Text(err.Error()))
			return false
		}
	case <-ctx.Done():
		_ = process.Signal(cmd, syscall.SIGKILL)
		<-finished
		return false
	}
	if spec.LoginFile == "" {
		return true
	}
	after := spec.loginFile(home)
	return after != nil && (before == nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) || before.Size() != after.Size())
}

// Only the file's metadata tells whether the CLI saved an account. Its
// contents are never opened.
func (spec Spec) loginFile(home string) os.FileInfo {
	if spec.LoginFile == "" || strings.TrimSpace(home) == "" {
		return nil
	}
	info, err := os.Stat(filepath.Join(home, filepath.FromSlash(spec.LoginFile)))
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return nil
	}
	return info
}
