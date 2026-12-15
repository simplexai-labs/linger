package acpharness

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
)

const (
	kimiHarnessID  = "kimi"
	mcodeHarnessID = "mcode"
)

const kimiCodeIconSVG = `<svg viewBox="0 0 24 24" xmlns="http://www.w3.org/2000/svg"><title>Kimi Code</title><rect x="1" y="1" width="22" height="22" rx="5" fill="#17142B"/><path d="M6 5h3.4v5.8l5.3-5.8h4.4l-6.2 6.5 6.5 7.5h-4.6l-5.4-6.2v6.2H6V5z" fill="#A9A0FF"/><circle cx="18.5" cy="5.5" r="2" fill="#68E0C4"/></svg>`

const miniMaxCodeIconSVG = `<svg viewBox="0 0 24 24" xmlns="http://www.w3.org/2000/svg"><title>MiniMax Code</title><defs><linearGradient id="mm-bg" x1="3" y1="2" x2="21" y2="22" gradientUnits="userSpaceOnUse"><stop stop-color="#FF655A"/><stop offset="1" stop-color="#B43AF1"/></linearGradient></defs><rect x="1" y="1" width="22" height="22" rx="5" fill="url(#mm-bg)"/><path d="M5 17V7h3.4l3.6 5.3 3.6-5.3H19v10h-3.4v-5.8L12 16.6l-3.6-5.4V17H5z" fill="#fff"/></svg>`

func kimiCodeBuiltinSpec() Spec {
	return Spec{
		ID:             kimiHarnessID,
		Name:           "Kimi Code",
		PluginVersion:  "2.10.1",
		IconSVG:        kimiCodeIconSVG,
		Description:    "Kimi Code CLI over ACP with a Linger-isolated home and account login.",
		Source:         "builtin",
		Command:        "kimi",
		Args:           []string{"acp"},
		NPMPackage:     "@moonshot-ai/kimi-code",
		InstallHint:    "npm install -g @moonshot-ai/kimi-code, then run `kimi acp --login` with KIMI_CODE_HOME=~/.linger/kimi-code.",
		DocsURL:        "https://moonshotai.github.io/kimi-code/en/reference/kimi-acp",
		DefaultEnabled: true,
		RequireLabeled: true,
		HasLocalCredential: func(env map[string]string) bool {
			return curatedHarnessHasLocalCredential(kimiHarnessID, env)
		},
	}
}

func miniMaxCodeBuiltinSpec() Spec {
	return Spec{
		ID:             mcodeHarnessID,
		Name:           "MiniMax Code",
		PluginVersion:  "0.8.8",
		IconSVG:        miniMaxCodeIconSVG,
		Description:    "MiniMax Code (mcode) over ACP with a Linger-isolated data directory and account login.",
		Source:         "builtin",
		Command:        "mcode",
		Args:           []string{"acp"},
		InstallHint:    "Install with MiniMax Code's official installer, then run `mcode login` with MINIMAX_DATA_DIR=~/.linger/minimax.",
		DocsURL:        "https://github.com/MiniMax-AI/minimax-code/tree/main/packages/code-acp",
		DefaultEnabled: true,
		RequireLabeled: true,
		AllowedEnv: []EnvKeySpec{
			{Key: "MCODE_PROVIDER_API_KEY", Label: "MiniMax API key (or use mcode login)", Secret: true, Required: true, Placeholder: "MiniMax API key"},
		},
		HasLocalCredential: func(env map[string]string) bool {
			return curatedHarnessHasLocalCredential(mcodeHarnessID, env)
		},
	}
}

func curatedHarnessHome(spec Spec, env map[string]string) string {
	if spec.Source != "builtin" || (spec.ID != kimiHarnessID && spec.ID != mcodeHarnessID) {
		return ""
	}
	home := strings.TrimSpace(env["HOME"])
	if home == "" {
		home = strings.TrimSpace(env["USERPROFILE"])
	}
	if !filepath.IsAbs(home) {
		return ""
	}
	switch spec.ID {
	case kimiHarnessID:
		return filepath.Join(home, ".linger", "kimi-code")
	case mcodeHarnessID:
		return filepath.Join(home, ".linger", "minimax")
	default:
		return ""
	}
}

func curatedHarnessRuntimeEnv(spec Spec, baseEnv map[string]string) map[string]string {
	home := curatedHarnessHome(spec, baseEnv)
	if home == "" {
		return baseEnv
	}
	env := maps.Clone(baseEnv)
	switch spec.ID {
	case kimiHarnessID:
		for key := range env {
			if strings.HasPrefix(key, "KIMI_MODEL_") {
				delete(env, key)
			}
		}
		env["KIMI_CODE_HOME"] = home
	case mcodeHarnessID:
		delete(env, "MINIMAX_PROFILE")
		delete(env, "MAVIS_DATA_DIR")
		delete(env, "__MAVIS_RUNTIME_MANAGED")
		env["MINIMAX_DATA_DIR"] = home
	}
	return env
}

func prepareCuratedHarnessRuntime(spec Spec, env map[string]string) error {
	home := curatedHarnessHome(spec, env)
	if home == "" {
		if spec.Source == "builtin" && (spec.ID == kimiHarnessID || spec.ID == mcodeHarnessID) {
			return errors.New(spec.Name + " requires an absolute HOME for its Linger-isolated data directory")
		}
		return nil
	}
	return privatefs.EnsureDir(home)
}

func curatedHarnessCredentialPath(spec Spec, env map[string]string) string {
	home := curatedHarnessHome(spec, env)
	if home == "" {
		return ""
	}
	if spec.ID == kimiHarnessID {
		return filepath.Join(home, "credentials", "kimi-code.json")
	}
	return filepath.Join(home, "config.yaml")
}

func curatedHarnessHasLocalCredential(harnessID string, env map[string]string) bool {
	credentialPath := curatedHarnessCredentialPath(Spec{ID: harnessID, Source: "builtin"}, env)
	if credentialPath == "" {
		return false
	}
	info, err := os.Stat(credentialPath)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

func findCuratedHarnessExecutable(spec Spec, env, overrides map[string]string) (entryPath, resolvedPath string, modUnixNs int64, handled bool) {
	if spec.Source != "builtin" || (spec.ID != kimiHarnessID && spec.ID != mcodeHarnessID) {
		return "", "", 0, false
	}
	override := strings.TrimSpace(overrides["LINGER_KIMI_PATH"])
	if spec.ID == mcodeHarnessID {
		override = strings.TrimSpace(overrides["LINGER_MCODE_PATH"])
	}
	if override != "" {
		if !filepath.IsAbs(override) {
			return "", "", 0, true
		}
		entry, resolved, mod := provider.ResolveHarnessExecutable(override, env)
		return entry, resolved, mod, true
	}
	if entry, resolved, mod := provider.ResolveHarnessExecutable(spec.Command, env); resolved != "" {
		return entry, resolved, mod, true
	}
	if runtime.GOOS == "windows" {
		return "", "", 0, spec.ID == mcodeHarnessID
	}
	home := strings.TrimSpace(env["HOME"])
	if home == "" {
		home = strings.TrimSpace(env["USERPROFILE"])
	}
	if !filepath.IsAbs(home) {
		return "", "", 0, spec.ID == mcodeHarnessID
	}
	var candidates []string
	if spec.ID == kimiHarnessID {
		candidates = []string{filepath.Join(home, ".local", "bin", "kimi")}
	} else {
		candidates = []string{
			filepath.Join(home, ".minimax-code", "current", "bin", "mcode"),
			filepath.Join(home, ".minimax-code", "bin", "mcode"),
		}
	}
	for _, candidate := range candidates {
		if entry, resolved, mod := provider.ResolveHarnessExecutable(candidate, env); resolved != "" {
			return entry, resolved, mod, true
		}
	}
	return "", "", 0, spec.ID == mcodeHarnessID
}
