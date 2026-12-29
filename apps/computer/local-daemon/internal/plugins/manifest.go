package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
	"gopkg.in/yaml.v3"
)

var (
	authorizationOrigin = regexp.MustCompile(`^https://(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)
	pluginIDPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	envKeyPattern       = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	npmPackagePattern   = regexp.MustCompile(`^(?:@[a-z0-9][a-z0-9._~-]*/)?[a-z0-9][a-z0-9._~-]*@(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)(?:-[0-9a-zA-Z-]+(?:\.[0-9a-zA-Z-]+)*)?$`)
	reservedIDs         = map[string]bool{
		"codex":             true,
		"claude":            true,
		"pi":                true,
		"antigravity":       true,
		"acp":               true,
		LocalPolicyPluginID: true,
	}
	paintURL       = regexp.MustCompile(`(?i)url\s*\(`)
	localPaint     = regexp.MustCompile(`(?i)^url\(\s*#[a-z_][a-z0-9_.:-]*\s*\)$`)
	allowedSVGTags = map[string]bool{
		"svg":            true,
		"title":          true,
		"desc":           true,
		"path":           true,
		"g":              true,
		"circle":         true,
		"rect":           true,
		"line":           true,
		"polyline":       true,
		"polygon":        true,
		"ellipse":        true,
		"defs":           true,
		"lineargradient": true,
		"radialgradient": true,
		"stop":           true,
		"clippath":       true,
		"mask":           true,
		"symbol":         true,
		"use":            true,
	}
	forbiddenExactEnvKeys = map[string]bool{
		"GLIBC_TUNABLES":           true,
		"GCONV_PATH":               true,
		"HOSTALIASES":              true,
		"RES_OPTIONS":              true,
		"DOTNET_STARTUP_HOOKS":     true,
		"JAVA_TOOL_OPTIONS":        true,
		"JDK_JAVA_OPTIONS":         true,
		"HTTP_PROXY":               true,
		"HTTPS_PROXY":              true,
		"NO_PROXY":                 true,
		"ALL_PROXY":                true,
		"DBUS_SESSION_BUS_ADDRESS": true,
		"DISPLAY":                  true,
		"WAYLAND_DISPLAY":          true,
		"XDG_RUNTIME_DIR":          true,
		"XAUTHORITY":               true,

		"PATH":                   true,
		"HOME":                   true,
		"USERPROFILE":            true,
		"SHELL":                  true,
		"COMSPEC":                true,
		"PWD":                    true,
		"TMPDIR":                 true,
		"TMP":                    true,
		"TEMP":                   true,
		"NODE_OPTIONS":           true,
		"NODE_PATH":              true,
		"NODE_EXTRA_CA_CERTS":    true,
		"NODE_REDIRECT_WARNINGS": true,
		"PYTHONPATH":             true,
		"PYTHONHOME":             true,
		"PYTHONSTARTUP":          true,
		"PERL5OPT":               true,
		"RUBYOPT":                true,
		"BASH_ENV":               true,
		"ENV":                    true,
		"ZDOTDIR":                true,
		"IFS":                    true,
		"CDPATH":                 true,
		"SSL_CERT_FILE":          true,
		"SSL_CERT_DIR":           true,
		"CURL_CA_BUNDLE":         true,
		"REQUESTS_CA_BUNDLE":     true,
		"GIT_SSH":                true,
		"GIT_SSH_COMMAND":        true,
		"GIT_EXEC_PATH":          true,
		"SERVICE_TOKEN":          true,
	}
	forbiddenEnvPrefixes = []string{
		"LD_",
		"DYLD_",
		"LINGER_",
		"TEAMHUB_",
		"RUNNER_GATEWAY_",
		"MIRROR_",
		"ELECTRON_",
		"UV_",
		"NPM_CONFIG_",
	}
)

// EnvKeySpec describes one allowlisted business environment variable declared
// by a trusted local plugin definition.
type EnvKeySpec struct {
	Key         string `json:"key" yaml:"key"`
	Label       string `json:"label" yaml:"label"`
	Secret      bool   `json:"secret" yaml:"secret"`
	Required    bool   `json:"required,omitempty" yaml:"required,omitempty"`
	Placeholder string `json:"placeholder,omitempty" yaml:"placeholder,omitempty"`
}

// RuntimeManifestSpec allows an optional nested `runtime:` block in plugin manifests.
type RuntimeManifestSpec struct {
	Command     string   `json:"command,omitempty" yaml:"command,omitempty"`
	Args        []string `json:"args,omitempty" yaml:"args,omitempty"`
	NPMPackage  string   `json:"npm_package,omitempty" yaml:"npm_package,omitempty"`
	InstallHint string   `json:"install_hint,omitempty" yaml:"install_hint,omitempty"`
	LoginArgs   []string `json:"login_args,omitempty" yaml:"login_args,omitempty"`
	LoginFile   string   `json:"login_file,omitempty" yaml:"login_file,omitempty"`
}

// CLIAuthorization lists the browser origins a bundled Skill can use in chat.
type CLIAuthorization struct {
	Origins []string `json:"origins" yaml:"origins"`
}

type manifestVersion int

const currentManifestVersion manifestVersion = 1

// UnmarshalYAML prevents YAML from converting fractional versions to integers.
func (v *manifestVersion) UnmarshalYAML(node *yaml.Node) error {
	if node.ShortTag() != "!!int" {
		return errors.New("manifest_version must be an integer")
	}
	return node.Decode((*int)(v))
}

// Missing versions in local bundles and standalone Skills mean v1. An explicit
// null or unsupported version must never inherit that default.
func decodeLocalManifest(data []byte, decode func([]byte, any) error) (Spec, error) {
	spec := Spec{ManifestVersion: new(manifestVersion(1))}
	if err := decode(data, &spec); err != nil {
		return Spec{}, errors.New("invalid plugin manifest")
	}
	if spec.ManifestVersion == nil || *spec.ManifestVersion < 1 {
		return Spec{}, errors.New("manifest_version must be a positive integer")
	}
	if *spec.ManifestVersion > currentManifestVersion {
		return Spec{}, errors.New("unsupported manifest_version. Update Linger to install this plugin")
	}
	return spec, nil
}

// Spec is a locally trusted plugin definition providing an ACP 1.0 runtime,
// MCP connectors, and/or Agent Skills.
type Spec struct {
	ManifestVersion *manifestVersion `json:"manifest_version" yaml:"manifest_version"`
	Platforms       []string         `json:"platforms,omitempty" yaml:"platforms,omitempty"`
	Requirements    []string         `json:"requirements,omitempty" yaml:"requirements,omitempty"`
	unverified      bool
	official        bool
	hasBin          bool
	surfaceDigest   string
	stamp           string
	readInFull      bool
	verifiedAt      time.Time
	fingerprint     string
	sourcePath      string
	ID              string   `json:"id" yaml:"id"`
	Name            string   `json:"name" yaml:"name"`
	PluginVersion   string   `json:"plugin_version,omitempty" yaml:"plugin_version,omitempty"`
	IconSVG         string   `json:"icon_svg,omitempty" yaml:"icon_svg,omitempty"`
	Description     string   `json:"description,omitempty" yaml:"description,omitempty"`
	Command         string   `json:"command,omitempty" yaml:"command,omitempty"`
	Args            []string `json:"args,omitempty" yaml:"args,omitempty"`
	NPMPackage      string   `json:"npm_package,omitempty" yaml:"npm_package,omitempty"`
	InstallHint     string   `json:"install_hint,omitempty" yaml:"install_hint,omitempty"`
	// LoginArgs make Command open its provider's browser sign-in and exit.
	LoginArgs []string `json:"login_args,omitempty" yaml:"login_args,omitempty"`
	// LoginFile names a file under the home directory that Command writes only
	// after a completed sign-in, for a CLI whose exit code does not tell.
	LoginFile       string               `json:"login_file,omitempty" yaml:"login_file,omitempty"`
	Runtime         *RuntimeManifestSpec `json:"runtime,omitempty" yaml:"runtime,omitempty"`
	Channels        []ChannelSpec        `json:"channels,omitempty" yaml:"channels,omitempty"`
	Connectors      []ConnectorSpec      `json:"connectors,omitempty" yaml:"connectors,omitempty"`
	Skills          []SkillSpec          `json:"-" yaml:"-"`
	Authorization   *CLIAuthorization    `json:"authorization,omitempty" yaml:"authorization,omitempty"`
	SubscriptionURL string               `json:"subscription_url,omitempty" yaml:"subscription_url,omitempty"`
	DocsURL         string               `json:"docs_url,omitempty" yaml:"docs_url,omitempty"`

	AllowedEnv []EnvKeySpec `json:"allowed_env,omitempty" yaml:"allowed_env,omitempty"`
}

// IsForbiddenEnvKey reports whether key is malformed or reserved by the OS,
// runtime loader, or Linger control plane.
func IsForbiddenEnvKey(key string) bool {
	if !envKeyPattern.MatchString(key) {
		return true
	}
	if forbiddenExactEnvKeys[key] {
		return true
	}
	for _, prefix := range forbiddenEnvPrefixes {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// SanitizeIconSVG validates a static brand SVG icon, rejecting scripts,
// external resource references, event handlers, and XML directives.
func SanitizeIconSVG(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxIconSVGBytes || strings.ContainsRune(trimmed, '\x00') {
		return ""
	}
	decoder := xml.NewDecoder(strings.NewReader(trimmed))
	sawRoot := false
	depth := 0
	for {
		tok, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return ""
		}
		switch node := tok.(type) {
		case xml.Directive, xml.ProcInst:
			return ""
		case xml.StartElement:
			tag := strings.ToLower(node.Name.Local)
			if !allowedSVGTags[tag] {
				return ""
			}
			if depth == 0 {
				if sawRoot || tag != "svg" {
					return ""
				}
				sawRoot = true
			}
			depth++
			for _, attr := range node.Attr {
				attrName := strings.ToLower(attr.Name.Local)
				val := strings.TrimSpace(attr.Value)
				lowerVal := strings.ToLower(val)
				if strings.HasPrefix(attrName, "on") {
					return ""
				}
				if strings.Contains(lowerVal, "javascript:") ||
					strings.Contains(lowerVal, "vbscript:") ||
					strings.Contains(lowerVal, "data:") ||
					strings.Contains(lowerVal, "<script") {
					return ""
				}
				if attrName == "href" || attrName == "src" {
					if val != "" && !strings.HasPrefix(val, "#") {
						return ""
					}
				}
				if (paintURL.MatchString(val) && !localPaint.MatchString(val)) || strings.Contains(val, "\\") || strings.Contains(lowerVal, "/*") || strings.Contains(lowerVal, "@import") {
					return ""
				}
				if attrName == "style" && strings.Contains(lowerVal, "expression") {
					return ""
				}
			}
		case xml.EndElement:
			depth--
		}
	}
	if !sawRoot || depth != 0 {
		return ""
	}
	return trimmed
}

func isFlatManifest(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".yaml", ".yml", ".json":
		return true
	}
	return false
}

// InstallationDigest checks the destination by logical ID, including flat
// manifests whose filename is unrelated to the ID. Empty means unoccupied.
func InstallationDigest(dir, id string) (string, error) {
	if !filepath.IsAbs(dir) || !pluginIDPattern.MatchString(id) || reservedIDs[id] {
		return "", errors.New("invalid plugin destination")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if entry.IsDir() || !isFlatManifest(entry.Name()) {
			continue
		}
		data, readErr := privatefs.ReadFile(filepath.Join(dir, entry.Name()), maxManifestBytes)
		if readErr != nil {
			continue
		}
		spec, decodeErr := decodeLocalManifest(data, yaml.Unmarshal)
		if decodeErr == nil && strings.TrimSpace(spec.ID) == id {
			return "", errors.New("a local manifest already uses this plugin ID")
		}
	}
	root := filepath.Join(dir, id)
	if _, err := os.Lstat(root); errors.Is(err, os.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	return hashTree(root, installationContents)
}

// LoadLocalManifests reads owner-only (`0600`) plugin manifests from dir
// (either flat `*.{yaml,yml,json}` files or `<id>/manifest.{json,yaml,yml}`
// plugin directories). Invalid flat files are skipped. A damaged package
// retains only its disabled identity so the owner can remove it.
func LoadLocalManifests(dir string) []Spec {
	specs, _ := scanLocalManifests(context.Background(), dir, "", nil, nil)
	return specs
}

// A targeted change must verify the reviewed package, but never walk unrelated
// dependency trees. Flat manifests have arbitrary names, so still check their IDs.
// Only a missing directory means that nothing is installed. Any other read
// error leaves the installed set unknown.
func scanLocalManifests(ctx context.Context, dir, targetID string, previous map[string]resolvedPlugin, checks map[string]packageCheck) ([]Spec, error) {
	if strings.TrimSpace(dir) == "" || !filepath.IsAbs(dir) {
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out, rejected []Spec
	loadOne := func(manifestPath, pluginSubDir string, info os.FileInfo) {
		data, readErr := privatefs.ReadFile(manifestPath, maxManifestBytes)
		reject := func(reason string) {
			slog.Warn("local_plugin.manifest_rejected", "path", manifestPath, "reason", reason)
			if info == nil {
				return
			}
			// Only the containing directory identifies a damaged package.
			digest := fmt.Sprintf("%x", sha256.Sum256(data))
			if readErr != nil {
				digest = fmt.Sprintf("unreadable:%d:%d", info.Size(), info.ModTime().UnixNano())
			}
			rejected = append(rejected, unverifiedPackage(pluginSubDir, filepath.Base(pluginSubDir), digest))
		}
		if readErr != nil {
			reject("not_private_or_unreadable")
			return
		}
		spec, err := decodeLocalManifest(data, yaml.Unmarshal)
		if err != nil {
			reject(err.Error())
			return
		}
		if pluginSubDir != "" && strings.TrimSpace(spec.ID) != filepath.Base(pluginSubDir) {
			reject("package_id_mismatch")
			return
		}
		if targetID != "" && strings.TrimSpace(spec.ID) != targetID {
			return
		}
		if pluginSubDir != "" && strings.TrimSpace(spec.IconSVG) == "" {
			if iconBytes, iconErr := privatefs.ReadFile(filepath.Join(pluginSubDir, "icon.svg"), maxIconSVGBytes); iconErr == nil {
				spec.IconSVG = string(iconBytes)
			}
		}
		if pluginSubDir != "" {
			spec.Skills = discoverPluginSkills(pluginSubDir)
		}
		normalized, validationErr := normalizeLocalSpec(spec, seen)
		if validationErr != nil {
			reject(validationErr.Error())
			return
		}
		// A manifest cannot opt itself into execution or inherit a prior grant.
		normalized.sourcePath = manifestPath
		normalized.fingerprint = fmt.Sprintf("%x", sha256.Sum256(data))
		if pluginSubDir != "" {
			normalized.sourcePath = pluginSubDir
			if err := normalized.verifyPackage(ctx, previous[normalized.ID].spec, checks[normalized.ID]); err != nil {
				if ctx.Err() != nil {
					return
				}
				reason := "unreadable_package"
				if errors.Is(err, os.ErrInvalid) {
					reason = "unsupported_package_entry"
				}
				slog.Warn("local_plugin.package_rejected", "plugin_id", normalized.ID, "reason", reason)
				rejected = append(rejected, unverifiedPackage(pluginSubDir, normalized.Name, normalized.fingerprint))
				return
			}
			normalized.official = officialPackage(pluginSubDir)
		}
		seen[normalized.ID] = true
		out = append(out, normalized)
	}
	for _, entry := range entries {
		// Keep the packages already read, so the next scan can skip them.
		if ctx.Err() != nil {
			break
		}
		if entry.IsDir() {
			if (targetID != "" && entry.Name() != targetID) || !pluginIDPattern.MatchString(entry.Name()) || reservedIDs[entry.Name()] {
				continue
			}
			subDir := filepath.Join(dir, entry.Name())
			for _, candidate := range []string{"manifest.json", "manifest.yaml", "manifest.yml"} {
				manifestPath := filepath.Join(subDir, candidate)
				if info, statErr := os.Lstat(manifestPath); statErr == nil && (info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0) {
					loadOne(manifestPath, subDir, info)
					break
				}
			}
			continue
		}
		if !isFlatManifest(entry.Name()) {
			continue
		}
		loadOne(filepath.Join(dir, entry.Name()), "", nil)
	}
	// A recovery entry must never shadow a valid stand-alone manifest.
	for _, spec := range rejected {
		if !seen[spec.ID] {
			out = append(out, spec)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, ctx.Err()
}

// A recovery fingerprint permits removal only and cannot stand in for consent.
func unverifiedPackage(dir, name, digest string) Spec {
	id := filepath.Base(dir)
	return Spec{ID: id, Name: name, sourcePath: dir, unverified: true,
		fingerprint: fmt.Sprintf("%x", sha256.Sum256([]byte("unverified:"+id+":"+digest)))}
}

const unsupportedPlatform = "This plugin does not support this Computer's operating system."

func (spec Spec) supportsHost() bool {
	platform := runtime.GOOS
	if platform == "darwin" {
		platform = "macos"
	}
	return len(spec.Platforms) == 0 || slices.Contains(spec.Platforms, platform)
}

func normalizeLocalSpec(spec Spec, seen map[string]bool) (Spec, error) {
	if spec.Runtime != nil && strings.TrimSpace(spec.Command) == "" {
		spec.Command = spec.Runtime.Command
		if len(spec.Args) == 0 {
			spec.Args = spec.Runtime.Args
		}
		if spec.NPMPackage == "" {
			spec.NPMPackage = spec.Runtime.NPMPackage
		}
		if spec.InstallHint == "" {
			spec.InstallHint = spec.Runtime.InstallHint
		}
		if len(spec.LoginArgs) == 0 {
			spec.LoginArgs = spec.Runtime.LoginArgs
		}
		if spec.LoginFile == "" {
			spec.LoginFile = spec.Runtime.LoginFile
		}
	}
	spec.Runtime = nil

	spec.ID = strings.TrimSpace(spec.ID)
	spec.Name = strings.TrimSpace(spec.Name)
	spec.PluginVersion = clipString(strings.TrimSpace(spec.PluginVersion), 64)
	spec.Description = clipString(strings.TrimSpace(spec.Description), 280)
	spec.Command = strings.TrimSpace(spec.Command)
	spec.NPMPackage = strings.TrimSpace(spec.NPMPackage)
	spec.InstallHint = clipString(strings.TrimSpace(spec.InstallHint), 240)
	spec.DocsURL = strings.TrimSpace(spec.DocsURL)
	if !pluginIDPattern.MatchString(spec.ID) || reservedIDs[spec.ID] || seen[spec.ID] {
		return Spec{}, errors.New("invalid, reserved or duplicate plugin id")
	}
	for i, platform := range spec.Platforms {
		if !slices.Contains([]string{"macos", "linux", "windows"}, platform) || slices.Contains(spec.Platforms[:i], platform) {
			return Spec{}, errors.New("platforms must be distinct entries from macos, linux and windows")
		}
	}
	for i, command := range spec.Requirements {
		if len(spec.Requirements) > 16 || !dataFileName.MatchString(command) || slices.Contains(spec.Requirements[:i], command) {
			return Spec{}, errors.New("requirements must contain up to 16 distinct command names")
		}
	}
	if spec.NPMPackage != "" && !npmPackagePattern.MatchString(spec.NPMPackage) {
		return Spec{}, errors.New("npm_package requires an exact version, such as package@1.2.3")
	}
	cleanedConnectors, connOK := normalizeConnectorSpecs(spec.Connectors)
	if !connOK {
		return Spec{}, errors.New("invalid connector definition, data_file or unpinned npm_package")
	}
	spec.Connectors = cleanedConnectors
	if err := validateChannels(spec.Channels); err != nil {
		return Spec{}, err
	}

	if spec.Name == "" || len(spec.Name) > 120 {
		return Spec{}, errors.New("a plugin name of up to 120 bytes is required")
	}
	if spec.Command == "" && len(spec.Skills) == 0 && len(spec.Connectors) == 0 && len(spec.Channels) == 0 {
		return Spec{}, errors.New("declare a runtime command, a connector, a channel or a Skill")
	}
	if spec.Command != "" {
		if strings.ContainsRune(spec.Command, '\x00') {
			return Spec{}, errors.New("invalid runtime command")
		}
		// Command must be either a bare executable name (resolved on PATH) or an
		// explicit absolute path; relative paths with directory traversal are refused.
		if !filepath.IsAbs(spec.Command) && (strings.ContainsRune(spec.Command, '/') || strings.ContainsRune(spec.Command, '\\')) {
			return Spec{}, errors.New("use a command name or an absolute path")
		}
		for _, args := range [][]string{spec.Args, spec.LoginArgs} {
			if len(args) > 16 {
				return Spec{}, errors.New("runtime args and login_args must have at most 16 entries")
			}
			for _, arg := range args {
				if strings.ContainsRune(arg, '\x00') || len(arg) > 512 {
					return Spec{}, errors.New("invalid runtime argument or argument exceeds 512 bytes")
				}
			}
		}
	} else if len(spec.Args) > 0 || spec.NPMPackage != "" || len(spec.LoginArgs) > 0 {
		return Spec{}, errors.New("runtime args, login_args and npm_package require a command")
	}
	if file := spec.LoginFile; file != "" && (len(spec.LoginArgs) == 0 || len(file) > 256 || strings.ContainsAny(file, "\x00\\") || !filepath.IsLocal(file) || path.Clean(file) != file) {
		return Spec{}, errors.New("login_file must be a path inside the home directory, such as .config/example/auth.json, and requires login_args")
	}
	if len(spec.AllowedEnv) > 16 {
		return Spec{}, errors.New("at most 16 allowed_env entries are supported")
	}
	if auth := spec.Authorization; auth != nil {
		if len(spec.Skills) == 0 || len(auth.Origins) == 0 || len(auth.Origins) > 8 {
			return Spec{}, errors.New("authorization requires a bundled Skill and 1 to 8 origins")
		}
		origins := make(map[string]bool)
		for i, raw := range auth.Origins {
			origin := strings.ToLower(strings.TrimSuffix(raw, "/"))
			if len(origin) > 255 || !authorizationOrigin.MatchString(origin) || !publicEndpoint(origin) || origins[origin] {
				return Spec{}, errors.New("authorization.origins must be distinct public HTTPS origins without paths or ports")
			}
			auth.Origins[i], origins[origin] = origin, true
		}
	}
	spec.SubscriptionURL = strings.TrimSpace(spec.SubscriptionURL)
	if link := spec.SubscriptionURL; link != "" {
		if _, err := validateHTTPURL(link); err != nil || spec.Command == "" || len(link) > 512 || !strings.HasPrefix(strings.ToLower(link), "https://") || strings.ContainsAny(link, "?\\") {
			return Spec{}, errors.New("runtime subscription_url must be an HTTPS link without credentials, query or fragment")
		}
	}
	if spec.DocsURL != "" {
		if _, err := validateHTTPURL(spec.DocsURL); err != nil || len(spec.DocsURL) > 512 || strings.ContainsAny(spec.DocsURL, "?\\") {
			return Spec{}, errors.New("invalid docs_url")
		}
	}
	envSeen := map[string]bool{}
	cleanedEnv := make([]EnvKeySpec, 0, len(spec.AllowedEnv))
	for _, item := range spec.AllowedEnv {
		item.Key = strings.TrimSpace(item.Key)
		item.Label = strings.TrimSpace(item.Label)
		item.Placeholder = clipString(strings.TrimSpace(item.Placeholder), 160)
		if IsForbiddenEnvKey(item.Key) || envSeen[item.Key] || item.Label == "" || len(item.Label) > 120 {
			return Spec{}, errors.New("invalid or duplicate allowed_env key or label")
		}
		envSeen[item.Key] = true
		cleanedEnv = append(cleanedEnv, item)
	}
	for _, conn := range spec.Connectors {
		if (conn.AuthEnv != "" && !envSeen[conn.AuthEnv]) || (conn.DataFile != nil && envSeen[conn.DataFile.Env]) {
			return Spec{}, errors.New("connector auth_env must be in allowed_env and data_file.env must be separate")
		}
	}
	spec.IconSVG = SanitizeIconSVG(spec.IconSVG)
	spec.AllowedEnv = cleanedEnv
	return spec, nil
}

func validateHTTPURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 2048 || strings.Contains(trimmed, "#") {
		return "", errors.New("URL is invalid")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" {
		return "", errors.New("URL must be an http or https origin/path without credentials or query parameters")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("URL scheme must be http or https")
	}
	return strings.TrimRight(trimmed, "/"), nil
}

func validateEnvValue(spec EnvKeySpec, raw string) (string, error) {
	if strings.ContainsRune(raw, '\x00') || len(raw) > maxEnvValueBytes {
		return "", &PluginError{Code: CodeInvalidConfig, Message: fmt.Sprintf("%s exceeds the allowed length or contains invalid characters.", spec.Key)}
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	return trimmed, nil
}
