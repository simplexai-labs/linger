package native

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/process"
)

// DSHProbe is the result of one ACP handshake and empty session. It never
// copies credentials or settings between Harness homes.
type DSHProbe struct {
	Version                string
	AuthenticationRequired bool
	Models                 ModelList
}

// ProbeDSH verifies the installed DSH version and reads its model catalog from
// one ACP process. The invocation's DSH_HOME and profile are authoritative;
// tempBase is retained for callers that need a private scratch directory.
func ProbeDSH(ctx context.Context, inv Invocation, tempBase string) (DSHProbe, error) {
	if err := ctx.Err(); err != nil {
		return DSHProbe{}, err
	}
	prepared, release, err := PrepareDSHInvocationForCall(inv, tempBase)
	if err != nil {
		return DSHProbe{}, err
	}
	defer release()
	inv = prepared
	version, err := probeDSHVersion(ctx, inv)
	if err != nil {
		return DSHProbe{}, err
	}
	// DSH has an independent release line. The ACP handshake and model catalog
	// below are the compatibility gate; a numeric Linger version would reject
	// valid DSH builds such as 0.2.2-rc.5.
	probe := DSHProbe{Version: version}
	workDir, err := os.MkdirTemp(tempBase, "linger-dsh-probe-")
	if err != nil {
		return DSHProbe{}, fmt.Errorf("prepare DSH probe workspace: %w", err)
	}
	defer os.RemoveAll(workDir)
	proc, err := startDSHProcess(inv, workDir)
	if err != nil {
		return DSHProbe{}, err
	}
	defer proc.stop()
	if _, err := acpInitialize(ctx, proc.conn); err != nil {
		if tail := sanitizeDSHDiagnostic(proc.stderrTail(), inv); tail != "" {
			return DSHProbe{}, fmt.Errorf("DSH ACP handshake failed: %w; dsh stderr: %s", err, tail)
		}
		return DSHProbe{}, fmt.Errorf("DSH ACP handshake failed: %w", err)
	}
	raw, err := proc.conn.call(ctx, "session/new", map[string]any{"cwd": workDir, "mcpServers": []any{}})
	if err != nil {
		if acpNeedsAuth(err) {
			probe.AuthenticationRequired = true
			return probe, nil
		}
		return DSHProbe{}, fmt.Errorf("DSH session/new failed: %w", err)
	}
	var session struct {
		SessionID     string            `json:"sessionId"`
		ConfigOptions []dshConfigOption `json:"configOptions"`
	}
	if err := json.Unmarshal(raw, &session); err != nil || session.SessionID == "" {
		return DSHProbe{}, errors.New("DSH session/new returned no session")
	}
	probe.Models = dshCatalog(session.ConfigOptions)
	if err := dshApplyProviderMetadata(&probe.Models, invocationEnvironment(inv)); err != nil {
		return DSHProbe{}, fmt.Errorf("read DSH provider model metadata: %w", err)
	}
	return probe, nil
}

// dshApplyProviderMetadata fills capacities ACP's model selector does not carry
// from the same provider patch the invocation loaded.
func dshApplyProviderMetadata(models *ModelList, env map[string]string) error {
	path := strings.TrimSpace(env["DSH_PATCH_PATH"])
	if path == "" {
		return nil
	}
	patch, err := readDSHProfileMetadata(path)
	if err != nil {
		return err
	}
	configured, err := DSHProviderModels(patch)
	if err != nil {
		return err
	}
	byID := make(map[string]DSHProviderModel, len(configured))
	for _, model := range configured {
		value, _ := json.Marshal([]string{model.Provider, model.Model})
		byID[string(value)] = model
	}
	for index := range models.Models {
		model, ok := byID[models.Models[index].ID]
		if !ok {
			continue
		}
		models.Models[index].ContextWindow = model.ContextWindow
		if len(model.ReasoningEfforts) == 0 {
			models.Models[index].Effort = nil
			continue
		}
		efforts := &EffortSupport{Options: make([]EffortOption, 0, len(model.ReasoningEfforts))}
		for _, value := range model.ReasoningEfforts {
			efforts.Options = append(efforts.Options, EffortOption{Value: value, Label: effortLabel(value)})
			if efforts.Default == "" {
				efforts.Default = value
			}
		}
		models.Models[index].Effort = efforts
	}
	return nil
}

// DiscoverDSHModels lists models offered by the invocation's DSH profile.
func DiscoverDSHModels(ctx context.Context, inv Invocation, tempBase string) (ModelList, error) {
	probe, err := ProbeDSH(ctx, inv, tempBase)
	if err != nil {
		return ModelList{}, err
	}
	if probe.AuthenticationRequired {
		return ModelList{}, errors.New("DSH sign-in is required to list models")
	}
	if len(probe.Models.Models) == 0 {
		return ModelList{}, errors.New("DSH returned no selectable models")
	}
	return probe.Models, nil
}

func probeDSHVersion(ctx context.Context, inv Invocation) (string, error) {
	// Launcher flags must precede --version. With Electron this prevents
	// --version from being consumed by the embedded Node runtime.
	leading := inv.Leading
	inv.Leading = nil
	cmd := ownedCommand(ctx, inv, append(leading, "--version")...)
	output, err := runOutput(ctx, cmd)
	version, recognized := versionLine(string(output))
	if err != nil {
		return "", fmt.Errorf("DSH version probe failed: %w", explainDSHProbeError(err, inv))
	}
	if version == "" || !recognized {
		return "", errors.New("DSH version probe returned no recognizable version")
	}
	return version, nil
}

func explainDSHProbeError(err error, inv Invocation) error {
	explained := ExplainExecError(err)
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if detail := strings.TrimSpace(sanitizeDSHDiagnostic(string(exitErr.Stderr), inv)); detail != "" {
			return fmt.Errorf("%w; dsh stderr: %s", explained, truncateBytes(detail, 500))
		}
	}
	return explained
}

// sanitizeDSHDiagnostic removes the exact credential values this invocation
// injected before applying the generic diagnostic redactor. A provider may use
// an opaque reference name that the generic key=value patterns cannot infer.
func sanitizeDSHDiagnostic(text string, inv Invocation) string {
	env := invocationEnvironment(inv)
	refs := make(map[string]struct{})
	if path := strings.TrimSpace(env["DSH_PATCH_PATH"]); path != "" {
		if patch, err := readDSHProfileMetadata(path); err == nil {
			if configured, err := DSHProviderCredentialRefs(patch); err == nil {
				for _, ref := range configured {
					refs[ref] = struct{}{}
				}
			}
		}
	}
	for name := range env {
		upper := strings.ToUpper(name)
		if strings.Contains(upper, "SECRET") || strings.Contains(upper, "TOKEN") ||
			strings.Contains(upper, "PASSWORD") || strings.Contains(upper, "CREDENTIAL") ||
			strings.Contains(upper, "API_KEY") || strings.HasSuffix(upper, "_KEY") {
			refs[name] = struct{}{}
		}
	}
	values := make([]string, 0, len(refs))
	for name := range refs {
		if value := strings.TrimSpace(env[name]); value != "" {
			values = append(values, value)
		}
	}
	sort.Slice(values, func(left, right int) bool { return len(values[left]) > len(values[right]) })
	for _, value := range values {
		text = strings.ReplaceAll(text, value, "[redacted]")
	}
	return sanitizeDiagnostic(text)
}

// DSHLiveReply runs one bounded headless task and returns its final text. It
// uses read-only mode without approval prompts, so a live check cannot mutate
// the workspace or wait for a human.
func DSHLiveReply(ctx context.Context, inv Invocation, timeout time.Duration) (string, error) {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	prepared, release, err := PrepareDSHInvocationForCall(inv, "")
	if err != nil {
		return "", err
	}
	defer release()
	env := invocationEnvironment(prepared)
	env["DSH_PERMISSION_MODE"] = "read-only"
	inv = dshInvocationWithProfile(prepared, "headless")
	inv.Env = renderEnvironment(env)
	args := DSHHeadlessArgs("Reply with exactly: OK")
	cmd := ownedCommand(runCtx, inv, args...)
	cmd.WaitDelay = 2 * time.Second
	stdout, err := os.CreateTemp("", "linger-dsh-live-*")
	if err != nil {
		return "", err
	}
	path := stdout.Name()
	defer os.Remove(path)
	stderr := newErrorTail(nil, helperStderrTail)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err = process.Run(runCtx, cmd, pipeBudget(cmd))
	_ = stdout.Close()
	if err != nil {
		detail := strings.TrimSpace(sanitizeDSHDiagnostic(stderr.Tail(), inv))
		if detail == "" {
			detail = err.Error()
		}
		return "", fmt.Errorf("DSH live check failed: %s", sanitizeDiagnostic(detail))
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	return parseDSHLiveReply(file)
}

func parseDSHLiveReply(reader io.Reader) (string, error) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64<<10), 32<<20)
	for scanner.Scan() {
		var event struct {
			Type    string `json:"type"`
			Text    string `json:"text"`
			Message string `json:"message"`
			Reason  *struct {
				Kind string `json:"kind"`
			} `json:"reason"`
		}
		if json.Unmarshal(scanner.Bytes(), &event) != nil {
			continue
		}
		switch event.Type {
		case "error":
			return "", errors.New(sanitizeDiagnostic(event.Message))
		case "final":
			if event.Reason == nil || event.Reason.Kind != "completed" {
				return "", errors.New("DSH live check did not complete")
			}
			return event.Text, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("read DSH live-check events: %w", err)
	}
	return "", errors.New("DSH live check returned no final event")
}

// DSHHeadlessInvocationForProfile is used by callers that need to inspect the
// exact command without running it.
func DSHHeadlessInvocationForProfile(program string, env map[string]string) Invocation {
	return DSHHeadlessInvocation(program, env)
}
