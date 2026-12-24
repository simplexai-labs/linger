package localmodels

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/kitpolicy"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
)

// MinimumInferenceKitVersion is the first complete Kit after the independent 0.2.7 release.
const MinimumInferenceKitVersion = "0.2.8rc1"

func supportsInferenceKit(version string) bool {
	cmp, err := CompareKitVersion(version, MinimumInferenceKitVersion)
	// Only the pinned preview shipped the complete HTTP contract before 0.2.7.
	return err == nil && (cmp >= 0 || version == "0.2.7rc8" || version == "0.2.7-rc.8")
}

// PrepareInferenceKit rejects obsolete and unversioned tools before executing Python.
// A version alone cannot prove the package is intact or speaks the expected protocol.
func PrepareInferenceKit(ctx context.Context, python, module string) (*kitpolicy.Prepared, error) {
	tool := Tool{Python: python, ModuleDirectory: module}
	if !supportsInferenceKit(tool.VersionFromDisk()) {
		return nil, fmt.Errorf("localmodels Kit %s or later is required", MinimumInferenceKitVersion)
	}
	if !tool.hasManagement() || !tool.hasModelServer() || !tool.ownsLifecycle() || !tool.hasModule("model_audio.py") {
		return nil, errors.New("incomplete Kit HTTP runtime")
	}
	if readEngineUpdatePolicy(filepath.Join(module, "localmodels")) == nil {
		return nil, fmt.Errorf("invalid Kit engine update policy")
	}
	return kitpolicy.Prepare(ctx, python, module)
}

// A previous installation may have finished before computer.json was
// written. Reuse the signed selection before attempting another download.
func (u *KitUpdater) installedCandidate() (*toolHandleState, error) {
	for _, dir := range []string{u.toolsRoot, u.stateDir, u.baseDir} {
		if !filepath.IsAbs(dir) {
			return nil, errors.New("missing localmodels bootstrap directories")
		}
		if err := privatefs.EnsureDir(dir); err != nil {
			return nil, err
		}
	}
	res := ResolveEffectiveKit(u.toolsRoot, nil, ResolveEffectiveKitOptions{
		VerifyKitManifestOptions: u.verifyManifestOptions(), UpdateChannel: u.updateChannel,
	})
	if res.Tool == nil || !res.Tool.installed() {
		return nil, nil
	}
	res.Tool.StateDirectory, res.Tool.BaseDirectory = u.stateDir, u.baseDir
	return &toolHandleState{tool: res.Tool, origin: res.Origin}, nil
}
