package plugins

import (
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

// ImportManifest normalizes Desktop ZIP metadata without installing, probing or
// accessing credentials. Only Skill manifests and file sizes cross stdin with the manifest and icon.
func ImportManifest(r io.Reader) ([]byte, error) {
	var input struct {
		CatalogOnly bool
		Manifest    []byte
		Icon        []byte
		Skills      []struct {
			Folder   string
			Markdown []byte
			Sizes    []int64
		}
	}
	if json.NewDecoder(io.LimitReader(r, 40<<20)).Decode(&input) != nil || len(input.Skills) > maxPluginSkills {
		return nil, errors.New("invalid plugin archive metadata or too many Skills")
	}
	rawManifest := input.Manifest
	if rawManifest == nil {
		rawManifest = []byte("{}")
	}
	spec, err := decodeLocalManifest(rawManifest, json.Unmarshal)
	if err != nil {
		return nil, err
	}
	if input.Manifest != nil {
		var fields struct {
			Version    string                   `json:"version"`
			AllowedEnv []struct{ Secret *bool } `json:"allowed_env"`
		}
		var raw map[string]json.RawMessage
		if !utf8.Valid(input.Manifest) || json.Unmarshal(input.Manifest, &raw) != nil || json.Unmarshal(input.Manifest, &fields) != nil {
			return nil, errors.New("invalid manifest.json")
		}
		for _, key := range []string{"source", "builtin", "trusted", "credential_file"} {
			if _, ok := raw[key]; ok {
				return nil, errors.New("plugins cannot declare trust or host credential files")
			}
		}
		for _, item := range fields.AllowedEnv {
			if item.Secret == nil {
				return nil, errors.New("every allowed_env entry must declare secret")
			}
		}
		if spec.PluginVersion == "" {
			spec.PluginVersion = fields.Version
		}
	}
	for _, s := range input.Skills {
		var total int64
		for _, size := range s.Sizes {
			total += size
			if !validSkillSize(size, total) {
				return nil, errors.New("skill files must be at most 4 MiB each and 16 MiB per Skill")
			}
		}
		name, description, ok := parsePluginSkillFrontmatter(s.Markdown)
		if !ok || (s.Folder != "" && s.Folder != name) || (s.Folder == "" && (input.Manifest != nil || len(input.Skills) != 1)) {
			return nil, errors.New("each SKILL.md must be at most 64 KiB with a matching name and a description")
		}
		if input.Manifest == nil && len(spec.Skills) == 0 {
			spec.ID = strings.TrimRight(clipString(name, 32), "-")
			spec.Name, spec.Description = name, description
		}
		spec.Skills = append(spec.Skills, SkillSpec{Name: name, Description: description})
	}
	if strings.TrimSpace(spec.IconSVG) == "" {
		spec.IconSVG = string(input.Icon)
	}
	if strings.TrimSpace(spec.IconSVG) != "" && SanitizeIconSVG(spec.IconSVG) == "" {
		return nil, errors.New("invalid or unsafe plugin SVG icon")
	}
	normalized, err := normalizeLocalSpec(spec, nil)
	if err != nil {
		return nil, err
	}
	if !input.CatalogOnly && !normalized.supportsHost() {
		return nil, errors.New(unsupportedPlatform)
	}
	data, err := json.MarshalIndent(normalized, "", "  ")
	if err != nil || len(data)+1 > maxManifestBytes {
		return nil, errors.New("installed manifest.json exceeds 64 KiB")
	}
	return append(data, '\n'), nil
}

// PackageMetadata describes one isolated Desktop import without probing the
// machine, running commands or exposing arguments and credential declarations.
func PackageMetadata(dir string) ([]byte, error) {
	specs := LoadLocalManifests(dir)
	if len(specs) != 1 || specs[0].unverified {
		return nil, errors.New("expected one verified plugin package")
	}
	spec := specs[0]
	requirements := append([]string{}, spec.Requirements...)
	packages := []string{}
	urls := []string{}
	local := spec.hasLocalProcess() || spec.hasBin || spec.skillsRequireExecution() || spec.Authorization != nil || len(requirements) > 0
	// Only ZIP contents count. Installed dependencies and runner defaults
	// must never change a published package's prerequisites.
	windowsOnly := len(spec.Platforms) == 1 && spec.Platforms[0] == "windows"
	addCommand := func(command, npmPackage string) error {
		if command == "" {
			return nil
		}
		if !dataFileName.MatchString(command) {
			return errors.New("published plugins require a bare command name")
		}
		if _, path, _ := spec.packageExecutable(command, windowsOnly, "bin"); path != "" {
			return nil
		}
		if npmPackage != "" {
			if !slices.Contains(packages, npmPackage) {
				packages = append(packages, npmPackage)
			}
		} else if !slices.Contains(requirements, command) {
			requirements = append(requirements, command)
		}
		return nil
	}
	if err := addCommand(spec.Command, spec.NPMPackage); err != nil {
		return nil, err
	}
	for _, c := range spec.Connectors {
		if err := addCommand(c.Command, c.NPMPackage); err != nil {
			return nil, err
		}
		if c.URL != "" && !slices.Contains(urls, c.URL) {
			urls = append(urls, c.URL)
		}
	}
	return json.Marshal(map[string]any{
		"id": spec.ID, "name": spec.Name, "version": spec.PluginVersion,
		"manifest_version": spec.ManifestVersion, "description": spec.Description,
		"capabilities": specCapabilities(spec), "runs_local_code": local,
		"platforms": append([]string{}, spec.Platforms...), "requirements": requirements,
		"npm_packages": packages, "connector_urls": urls, "docs_url": spec.DocsURL, "icon_svg": spec.IconSVG,
	})
}
