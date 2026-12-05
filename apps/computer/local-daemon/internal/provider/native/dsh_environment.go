package native

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
)

const (
	// DSHProviderPatchEnv names an operator-managed patch containing additional
	// DSH provider routes. It is merged with DSH_PATCH_PATH for each invocation.
	DSHProviderPatchEnv = "DSH_PROVIDER_PATCH_PATH"
	// DSHCredentialsEnv names a private JSON object mapping credential reference
	// names to values. Only references used by the merged provider patch are
	// injected, and the file is never copied into an Agent's RuntimeHome.
	DSHCredentialsEnv = "DSH_CREDENTIALS_FILE"
)

// PrepareDSHInvocation merges the operator's provider patch with the active DSH
// patch and injects only the credentials those providers reference. The returned
// release removes the temporary overlay after the DSH process has exited.
func PrepareDSHInvocation(program string, env map[string]string, tempBase string) (Invocation, func(), error) {
	prepared, release, err := prepareDSHEnvironment(env, tempBase)
	if err != nil {
		return Invocation{}, nil, err
	}
	return DSHInvocation(program, prepared), release, nil
}

// PrepareDSHInvocationForCall prepares an already-built invocation without
// rebuilding its carrier. In particular, a Windows mitigation launcher keeps
// the Electron executable and --expose-internals prefix that DSHInvocation
// cannot infer from the launcher path alone.
func PrepareDSHInvocationForCall(inv Invocation, tempBase string) (Invocation, func(), error) {
	prepared, release, err := prepareDSHEnvironment(invocationEnvironment(inv), tempBase)
	if err != nil {
		return Invocation{}, nil, err
	}
	inv.Env = renderEnvironment(prepared)
	inv.Leading = append([]string(nil), inv.Leading...)
	if patch := strings.TrimSpace(prepared["DSH_PATCH_PATH"]); patch != "" {
		replaced := false
		for index := 0; index+1 < len(inv.Leading); index++ {
			if inv.Leading[index] == "--patch" {
				inv.Leading[index+1] = patch
				replaced = true
				break
			}
		}
		if !replaced {
			position := len(inv.Leading)
			for index := 0; index+1 < len(inv.Leading); index++ {
				if inv.Leading[index] == "--profile" {
					position = index
					break
				}
			}
			inv.Leading = append(inv.Leading, "", "")
			copy(inv.Leading[position+2:], inv.Leading[position:])
			inv.Leading[position], inv.Leading[position+1] = "--patch", patch
		}
	}
	return inv, release, nil
}

func prepareDSHEnvironment(env map[string]string, tempBase string) (map[string]string, func(), error) {
	prepared := environmentMap(env)
	sourceHome := strings.TrimSpace(prepared["DSH_HOME"])
	basePatch := strings.TrimSpace(prepared["DSH_PATCH_PATH"])
	providerPatch := strings.TrimSpace(dshEnvironmentValue(prepared, DSHProviderPatchEnv))
	explicitProvider := providerPatch != ""
	if providerPatch == "" && sourceHome != "" {
		providerPatch = filepath.Join(sourceHome, "provider-overlay.yml")
	}

	var base []byte
	switch {
	case basePatch != "":
		if !filepath.IsAbs(basePatch) {
			return nil, nil, errors.New("DSH_PATCH_PATH must be absolute")
		}
		content, err := readDSHProfileMetadata(basePatch)
		if err != nil {
			return nil, nil, fmt.Errorf("read DSH base patch: %w", err)
		}
		base = content
	default:
		base = []byte("[]\n")
	}

	release := func() {}
	merged := false
	if providerPatch != "" {
		if !filepath.IsAbs(providerPatch) {
			return nil, nil, errors.New("DSH provider patch must be absolute")
		}
		provider, err := readDSHProfileMetadata(providerPatch)
		if err == nil {
			base, err = MergeDSHProviderPatch(base, provider)
			if err != nil {
				return nil, nil, fmt.Errorf("merge DSH provider patch: %w", err)
			}
			merged = true
		} else if explicitProvider || !errors.Is(err, os.ErrNotExist) {
			return nil, nil, fmt.Errorf("read DSH provider patch: %w", err)
		}
	}
	if merged {
		directory, err := os.MkdirTemp(tempBase, "linger-dsh-overlay-")
		if err != nil {
			return nil, nil, fmt.Errorf("prepare DSH overlay directory: %w", err)
		}
		release = func() { _ = os.RemoveAll(directory) }
		if err := protectPrivateDir(directory); err != nil {
			release()
			return nil, nil, err
		}
		path := filepath.Join(directory, "cordis.patch.yml")
		if err := privatefs.WriteFile(path, base, true); err != nil {
			release()
			return nil, nil, fmt.Errorf("write DSH provider overlay: %w", err)
		}
		prepared["DSH_PATCH_PATH"] = path
	}

	refs, err := DSHProviderCredentialRefs(base)
	if err != nil {
		release()
		return nil, nil, fmt.Errorf("inspect DSH provider credentials: %w", err)
	}
	if len(refs) > 0 {
		credentialPath := strings.TrimSpace(dshEnvironmentValue(prepared, DSHCredentialsEnv))
		explicitCredential := credentialPath != ""
		if credentialPath == "" && sourceHome != "" {
			credentialPath = filepath.Join(sourceHome, "provider-credentials.json")
		}
		if credentialPath != "" {
			if !filepath.IsAbs(credentialPath) {
				release()
				return nil, nil, errors.New("DSH credential file must be absolute")
			}
			content, readErr := privatefs.ReadFile(credentialPath, 1<<20)
			if readErr == nil {
				var credentials map[string]string
				if err := json.Unmarshal(content, &credentials); err != nil {
					release()
					return nil, nil, errors.New("DSH credential file must be a JSON object of strings")
				}
				for _, ref := range refs {
					if prepared[ref] != "" {
						continue
					}
					value := strings.TrimSpace(credentials[ref])
					if value != "" {
						prepared[ref] = value
					}
				}
			} else if explicitCredential {
				release()
				if errors.Is(readErr, os.ErrNotExist) {
					return nil, nil, errors.New("DSH credential file does not exist")
				}
				return nil, nil, fmt.Errorf("read DSH provider credentials: %w", readErr)
			} else if !errors.Is(readErr, os.ErrNotExist) {
				release()
				return nil, nil, fmt.Errorf("read DSH provider credentials: %w", readErr)
			}
		}
	}
	return prepared, release, nil
}

func dshEnvironmentValue(environment map[string]string, name string) string {
	return environment[name]
}

// InvocationEnvironment returns a detached copy of the environment an
// Invocation carries. It is used by callers that add one per-call overlay
// without losing provider routes or credential injection.
func InvocationEnvironment(inv Invocation) map[string]string {
	return invocationEnvironment(inv)
}
