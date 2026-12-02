package computerconfig

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/harnessdescriptor"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
)

var allRuntimeTypes = []string{"codex", "claude", "pi", "antigravity"}

// SelectedRuntimePath returns the executable path selected by LINGER_<TYPE>_PATH
// in the source environment for any built-in Runtime or valid custom harness ID
// (with hyphens mapped to underscores, e.g., my-agent -> LINGER_MY_AGENT_PATH).
func SelectedRuntimePath(environment map[string]string, runtimeType string) string {
	switch runtimeType {
	case "codex":
		return environment["LINGER_CODEX_PATH"]
	case "claude":
		return environment["LINGER_CLAUDE_PATH"]
	case "pi":
		return environment["LINGER_PI_PATH"]
	case "antigravity":
		return environment["LINGER_ANTIGRAVITY_PATH"]
	default:
		envKey, ok := harnessdescriptor.PathEnvVar(runtimeType)
		if !ok {
			return ""
		}
		return environment[envKey]
	}
}

// RuntimeDiscoveryRequest configures a single-shot Runtime discovery call
// shared between the local control CLI (`linger-computer`) and the daemon's
// stateless `probe-runtimes` command.
type RuntimeDiscoveryRequest struct {
	ConfiguredPaths  map[string]string
	BundledPaths     map[string]string
	Environment      map[string]string
	Runtimes         []string
	SkipModelCatalog bool
	Timeout          time.Duration
	// TempBase holds per-probe temporary directories inside a private state
	// directory; when non-empty it must be absolute, and empty falls back to
	// the OS temporary directory.
	TempBase string
	// RequireAbsolutePaths rejects relative paths in ConfiguredPaths and ignores
	// relative LINGER_<TYPE>_PATH values.
	RequireAbsolutePaths bool
	// CustomHarnesses overrides automatic Computer-local descriptor loading when
	// non-nil. When nil, RuntimeDiscoveryOptions loads descriptors from
	// harnessdescriptor.LoadFromEnvironment(request.Environment).
	CustomHarnesses []harnessdescriptor.Descriptor
}

// RuntimeDiscoveryOptions resolves explicit and LINGER_<TYPE>_PATH overrides,
// validates any Runtime selection, loads Computer-local custom harness
// descriptors, and scrubs internal/sensitive variables via RuntimeEnvironment
// before constructing provider.DiscoveryOptions.
func RuntimeDiscoveryOptions(request RuntimeDiscoveryRequest) (provider.DiscoveryOptions, error) {
	customHarnesses := request.CustomHarnesses
	if customHarnesses == nil {
		customHarnesses = harnessdescriptor.LoadFromEnvironment(request.Environment).Descriptors
	}
	if len(request.Runtimes) > 0 {
		if err := provider.ValidateRuntimeSelectionWithHarnesses(request.Runtimes, customHarnesses); err != nil {
			return provider.DiscoveryOptions{}, err
		}
	}
	tempBase := strings.TrimSpace(request.TempBase)
	if tempBase != "" && !filepath.IsAbs(tempBase) {
		return provider.DiscoveryOptions{}, errors.New("TempBase must be absolute")
	}
	runtimeTypes := make([]string, 0, len(allRuntimeTypes)+len(customHarnesses))
	runtimeTypes = append(runtimeTypes, allRuntimeTypes...)
	for _, desc := range customHarnesses {
		if desc.Validate() == nil {
			runtimeTypes = append(runtimeTypes, desc.ID)
		}
	}
	selected := map[string]string{}
	for _, runtimeType := range runtimeTypes {
		explicit := strings.TrimSpace(request.ConfiguredPaths[runtimeType])
		if explicit != "" {
			if request.RequireAbsolutePaths && !filepath.IsAbs(explicit) {
				return provider.DiscoveryOptions{}, fmt.Errorf("--%s-path must be absolute", runtimeType)
			}
			selected[runtimeType] = explicit
			continue
		}
		if fromEnv := strings.TrimSpace(SelectedRuntimePath(request.Environment, runtimeType)); fromEnv != "" {
			if !request.RequireAbsolutePaths || filepath.IsAbs(fromEnv) {
				selected[runtimeType] = fromEnv
			}
		}
	}
	return provider.DiscoveryOptions{
		ConfiguredPaths:  selected,
		BundledPaths:     request.BundledPaths,
		Environment:      RuntimeEnvironment(request.Environment, ""),
		Runtimes:         request.Runtimes,
		SkipModelCatalog: request.SkipModelCatalog,
		Timeout:          request.Timeout,
		TempBase:         tempBase,
		CustomHarnesses:  customHarnesses,
	}, nil
}
